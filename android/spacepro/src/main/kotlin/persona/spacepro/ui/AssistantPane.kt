package persona.spacepro.ui

import android.view.View
import androidx.compose.animation.AnimatedVisibility
import androidx.compose.animation.expandVertically
import androidx.compose.animation.fadeIn
import androidx.compose.animation.fadeOut
import androidx.compose.animation.shrinkVertically
import androidx.compose.foundation.Image
import androidx.compose.foundation.background
import androidx.compose.foundation.border
import androidx.compose.foundation.clickable
import androidx.compose.foundation.gestures.detectDragGestures
import androidx.compose.foundation.gestures.scrollBy
import androidx.compose.foundation.text.BasicTextField
import androidx.compose.foundation.text.KeyboardActions
import androidx.compose.foundation.text.KeyboardOptions
import androidx.compose.foundation.layout.Arrangement
import androidx.compose.foundation.layout.Box
import androidx.compose.foundation.layout.BoxWithConstraints
import androidx.compose.foundation.layout.Column
import androidx.compose.foundation.layout.Row
import androidx.compose.foundation.layout.defaultMinSize
import androidx.compose.foundation.layout.heightIn
import androidx.compose.foundation.layout.fillMaxSize
import androidx.compose.foundation.layout.fillMaxWidth
import androidx.compose.foundation.layout.padding
import androidx.compose.foundation.layout.size
import androidx.compose.foundation.layout.widthIn
import androidx.compose.foundation.lazy.LazyRow
import androidx.compose.foundation.lazy.LazyColumn
import androidx.compose.foundation.lazy.items
import androidx.compose.foundation.lazy.rememberLazyListState
import androidx.compose.foundation.shape.CircleShape
import androidx.compose.foundation.shape.RoundedCornerShape
import androidx.annotation.StringRes
import androidx.compose.runtime.Composable
import androidx.compose.runtime.DisposableEffect
import androidx.compose.runtime.LaunchedEffect
import androidx.compose.runtime.derivedStateOf
import androidx.compose.runtime.getValue
import androidx.compose.runtime.mutableFloatStateOf
import androidx.compose.runtime.mutableIntStateOf
import androidx.compose.runtime.mutableStateOf
import androidx.compose.runtime.remember
import androidx.compose.runtime.rememberCoroutineScope
import androidx.compose.runtime.rememberUpdatedState
import androidx.compose.runtime.setValue
import androidx.compose.runtime.snapshotFlow
import androidx.compose.runtime.withFrameNanos
import androidx.compose.ui.Alignment
import androidx.compose.ui.focus.FocusRequester
import androidx.compose.ui.focus.focusRequester
import androidx.compose.ui.graphics.Color
import androidx.compose.ui.graphics.ImageBitmap
import androidx.compose.ui.graphics.SolidColor
import androidx.compose.ui.graphics.graphicsLayer
import androidx.compose.ui.input.pointer.pointerInput
import androidx.compose.ui.layout.ContentScale
import androidx.compose.ui.layout.onSizeChanged
import androidx.compose.ui.unit.IntSize
import androidx.compose.ui.Modifier
import androidx.compose.ui.draw.clip
import androidx.compose.ui.platform.LocalContext
import androidx.compose.ui.platform.LocalView
import androidx.compose.ui.res.painterResource
import androidx.compose.ui.res.pluralStringResource
import androidx.compose.ui.res.stringResource
import androidx.compose.ui.semantics.Role
import androidx.compose.ui.semantics.contentDescription
import androidx.compose.ui.semantics.semantics
import androidx.compose.ui.text.input.ImeAction
import androidx.compose.ui.text.style.TextOverflow
import androidx.compose.ui.unit.dp
import com.pico.spatial.ui.design.Button
import com.pico.spatial.ui.design.ButtonDefaults
import com.pico.spatial.ui.design.Icon
import com.pico.spatial.ui.design.PicoTheme
import com.pico.spatial.ui.design.Text
import com.pico.spatial.ui.foundation.hover.spatialHoverEffect
import kotlinx.coroutines.Dispatchers
import kotlinx.coroutines.currentCoroutineContext
import kotlinx.coroutines.ensureActive
import kotlinx.coroutines.flow.MutableStateFlow
import kotlinx.coroutines.flow.StateFlow
import kotlinx.coroutines.flow.collectLatest
import kotlinx.coroutines.flow.distinctUntilChanged
import kotlinx.coroutines.flow.first
import kotlinx.coroutines.launch
import kotlinx.coroutines.withContext
import persona.core.contracts.AgentState
import persona.core.contracts.ImagePayload
import persona.core.contracts.Session
import persona.core.contracts.SessionKey
import persona.core.domain.sort.canSend
import persona.spacepro.R
import persona.spacepro.photo.PendingPhoto
import persona.spacepro.photo.PhotoFailure
import persona.spacepro.photo.PhotoMessage
import persona.spacepro.photo.PhotoSizingPolicy
import persona.spacepro.photo.PhotoState
import persona.spacepro.photo.SendGate
import persona.spacepro.state.OptimisticStatus
import persona.spacepro.state.PairingStatus
import persona.spacepro.state.ScrollTailFingerprint
import persona.spacepro.state.SpatialBottomPinTracker
import persona.spacepro.state.SpatialFollowBottomPolicy
import persona.spacepro.state.SpatialTranscriptActionsModel
import persona.spacepro.state.SpatialTranscriptPagingModel
import persona.spacepro.state.SpatialUnreadTailTracker
import java.lang.ref.WeakReference
import java.security.MessageDigest
import persona.spacepro.state.SpatialLightboxPan
import persona.spacepro.state.SpatialUiState
import persona.spacepro.state.VoiceMeterFrame
import persona.spacepro.state.WorkspaceMode
import persona.spacepro.state.TranscriptRow
import persona.spacepro.state.projectTranscriptRows

private val SilentMeterFlow: StateFlow<VoiceMeterFrame> = MutableStateFlow(VoiceMeterFrame.Silent)

/**
 * Everyday-first Assistant experience (Super Rule 4):
 * - Plain language, zero developer jargon or debug controls.
 * - Collapsed-by-default tool execution (Super Rule 2) with smooth manual expand/collapse.
 * - Immediate local Processing feedback (Super Rule 5) & preserved drafts.
 * - Compact WeChat / Persona-aligned inline dictation right inside the composer.
 */
@Composable
fun AssistantPane(
    state: SpatialUiState,
    voiceMeterFlow: StateFlow<VoiceMeterFrame> = SilentMeterFlow,
    onStartDictation: (SessionKey, View?) -> Long = { _, _ -> 0L },
    onStopDictation: (sendNow: Boolean, captureToken: Long?) -> Unit = { _, _ -> },
    onCancelDictation: (captureToken: Long?) -> Unit = {},
    onUpdateDraft: (SessionKey, String) -> Unit,
    onSendMessage: (SessionKey, String, Set<String>?, Long?) -> Unit,
    onSendQuickPrompt: (SessionKey, String) -> Unit = { key, prompt -> onSendMessage(key, prompt, null, null) },
    onToggleToolGroup: (String) -> Unit,
    onRetryItems: ((SessionKey) -> Unit)? = null,
    onLoadChatImage: (suspend (SessionKey, String) -> ByteArray?)? = null,
    photoActions: PhotoComposerActions? = null,
    savedPromptActions: SavedPromptActions? = null,
    starredActions: StarredMessageActions? = null,
    swarmBoardActions: SwarmBoardActions? = null,
    transcriptPagingActions: TranscriptPagingActions? = null,
    onClearHighlightedMessage: (() -> Unit)? = null,
) {
    val activeSession = state.activeAssistantSession
    if (activeSession == null) {
        Box(modifier = Modifier.fillMaxSize().padding(32.dp), contentAlignment = Alignment.Center) {
            Text(
                text = stringResource(R.string.spacepro_empty_chat),
                style = spatialBodyStyle(),
                color = PicoTheme.colorScheme.labelSecondary,
            )
        }
        return
    }

    ConversationPane(
        session = activeSession,
        state = state,
        voiceMeterFlow = voiceMeterFlow,
        composerPlaceholder = stringResource(R.string.spacepro_composer_placeholder),
        onStartDictation = { view -> onStartDictation(activeSession.key, view) },
        onStopDictation = onStopDictation,
        onCancelDictation = onCancelDictation,
        onUpdateDraft = onUpdateDraft,
        onSendMessage = onSendMessage,
        onSendQuickPrompt = onSendQuickPrompt,
        onToggleToolGroup = onToggleToolGroup,
        onRetryItems = onRetryItems,
        onLoadChatImage = onLoadChatImage,
        photoActions = photoActions,
        savedPromptActions = savedPromptActions,
        starredActions = starredActions,
        swarmBoardActions = swarmBoardActions,
        transcriptPagingActions = transcriptPagingActions,
        onClearHighlightedMessage = onClearHighlightedMessage,
    )
}

/**
 * The composer's photo controls (#21529): take a photo for a conversation, remove it, or retry a failed one. Null
 * hides the camera; Demo mode hides it too, since there is no computer to send a photo to.
 */
class PhotoComposerActions(
    val onAttach: (SessionKey) -> Unit,
    val onRemove: (SessionKey, String) -> Unit,
    val onRetry: (SessionKey, String) -> Unit,
)

/** Plain words for a photo problem, in the tile and in the notice strip. */
@StringRes
fun photoFailureTextRes(reason: PhotoFailure): Int = when (reason) {
    PhotoFailure.NoCamera -> R.string.spacepro_photo_no_camera
    PhotoFailure.NoCameraApp -> R.string.spacepro_photo_no_camera_app
    PhotoFailure.PermissionDenied -> R.string.spacepro_photo_permission_denied
    PhotoFailure.Cancelled, PhotoFailure.CaptureFailed -> R.string.spacepro_photo_capture_failed
    PhotoFailure.Offline -> R.string.spacepro_photo_offline
    PhotoFailure.UploadOffline -> R.string.spacepro_photo_upload_offline
    PhotoFailure.UploadTooLarge -> R.string.spacepro_photo_upload_too_large
    PhotoFailure.UploadUnsupported -> R.string.spacepro_photo_upload_unsupported
    PhotoFailure.UploadFailed -> R.string.spacepro_photo_upload_failed
    PhotoFailure.DemoMode -> R.string.spacepro_photo_demo_unavailable
}

@Composable
fun ConnectionWelcome(
    state: SpatialUiState,
    onConnect: () -> Unit,
    onRetry: () -> Unit,
    onOtherMethods: () -> Unit,
) {
    val palette = LocalSpatialPalette.current
    val busy = state.autoPairingInProgress || state.pairingStatus is PairingStatus.Connecting
    val probe = state.localHubProbe
    val title = when {
        busy -> R.string.spacepro_connecting_mac_hub_title
        probe.detected -> R.string.spacepro_local_hub_detected_title
        probe.probing -> R.string.spacepro_checking_local_hub
        else -> R.string.spacepro_connect_computer
    }
    Box(Modifier.fillMaxSize().padding(SpatialTokens.GapRelaxed), contentAlignment = Alignment.Center) {
        Column(
            modifier = Modifier.widthIn(max = 480.dp),
            verticalArrangement = Arrangement.spacedBy(SpatialTokens.GapMin),
        ) {
            Text(stringResource(R.string.spacepro_app_name), style = spatialMetaStyle(), color = PicoTheme.colorScheme.labelSecondary)
            Text(stringResource(title), style = spatialHeroTitleStyle(), color = PicoTheme.colorScheme.labelPrimary)
            Text(probe.hubName?.takeIf { probe.detected && it.isNotBlank() } ?: stringResource(R.string.spacepro_welcome_subtitle),
                style = spatialBodyStyle(), color = PicoTheme.colorScheme.labelSecondary)
            if (state.pairingStatus is PairingStatus.Failed) {
                Text(localizedPairingError(state.pairingStatus.message), style = spatialMetaStyle(), color = palette.dangerAccent)
            }
            Row(horizontalArrangement = Arrangement.spacedBy(SpatialTokens.GapMin)) {
                if (!busy && !probe.probing) {
                    Button(onClick = if (probe.detected) onConnect else onRetry, modifier = Modifier.spatialHitTarget()) {
                        Text(stringResource(if (probe.detected) R.string.spacepro_connect_mac_hub else R.string.spacepro_retry_discovery),
                            style = spatialBodyStyle(), maxLines = 1)
                    }
                }
                Button(onClick = onOtherMethods, modifier = Modifier.spatialHitTarget(), colors = ButtonDefaults.buttonColors(
                    containerColor = PicoTheme.colorScheme.fillSecondary, contentColor = PicoTheme.colorScheme.labelPrimary,
                )) { Text(stringResource(R.string.spacepro_other_connect_ways), style = spatialBodyStyle(), maxLines = 1) }
            }
        }
    }
}

@Composable
fun ConversationPane(
    session: Session,
    state: SpatialUiState,
    composerPlaceholder: String,
    dictationOwner: persona.spacepro.state.SpatialDictationOwner = persona.spacepro.state.SpatialDictationOwner.Cockpit,
    voiceMeterFlow: StateFlow<VoiceMeterFrame> = SilentMeterFlow,
    onStartDictation: ((View?) -> Long)? = null,
    onStopDictation: ((sendNow: Boolean, captureToken: Long?) -> Unit)? = null,
    onCancelDictation: ((captureToken: Long?) -> Unit)? = null,
    onUpdateDraft: (SessionKey, String) -> Unit,
    onSendMessage: (SessionKey, String, Set<String>?, Long?) -> Unit,
    onSendQuickPrompt: (SessionKey, String) -> Unit = { key, prompt -> onSendMessage(key, prompt, null, null) },
    onToggleToolGroup: (String) -> Unit,
    onRetryItems: ((SessionKey) -> Unit)? = null,
    onLoadChatImage: (suspend (SessionKey, String) -> ByteArray?)? = null,
    photoActions: PhotoComposerActions? = null,
    savedPromptActions: SavedPromptActions? = null,
    starredActions: StarredMessageActions? = null,
    swarmBoardActions: SwarmBoardActions? = null,
    transcriptPagingActions: TranscriptPagingActions? = null,
    onClearHighlightedMessage: (() -> Unit)? = null,
) {
    val palette = LocalSpatialPalette.current
    val context = LocalContext.current
    val hubGen = state.machineTelemetry.hubGeneration
    val rawItems = state.itemsBySession[session.key].orEmpty()
    val itemsLoad = state.itemsLoadBySession[session.key]
    val optimistic = state.optimisticMessages[session.key].orEmpty()
    val textStabilizer = remember(session.key) { TranscriptRowTextStabilizer() }
    val rows = remember(rawItems, optimistic) {
        textStabilizer.stabilize(projectTranscriptRows(rawItems, optimistic))
    }
    val isStreamingSession = session.agentState == AgentState.Working
    val finalizedChunkMemo = remember(session.key) { SpatialConversationChunkMemo() }
    var chunkWarmEpoch by remember(session.key) { mutableIntStateOf(0) }
    val timelineResult = remember(rows, isStreamingSession, chunkWarmEpoch) {
        flattenTimelineItems(
            rows = rows,
            isStreamingTail = isStreamingSession,
            finalizedMemo = finalizedChunkMemo,
        )
    }
    val timelineItems = timelineResult.items
    val latestPendingLarge by rememberUpdatedState(timelineResult.pendingLargeFinalized)
    LaunchedEffect(session.key) {
        snapshotFlow { latestPendingLarge }
            .distinctUntilChanged()
            .collectLatest { pending ->
                if (pending.isEmpty()) return@collectLatest
                warmLargeMarkdownBatch(
                    pending = pending,
                    memo = finalizedChunkMemo,
                    dispatcher = Dispatchers.Default,
                )
                chunkWarmEpoch++
            }
    }
    var lightboxBitmap by remember(hubGen, session.key) { mutableStateOf<ImageBitmap?>(null) }
    var copiedRowId by remember(hubGen, session.key) { mutableStateOf<String?>(null) }
    var copiedBadgeNonce by remember(hubGen, session.key) { mutableIntStateOf(0) }
    val copyClipLabel = stringResource(R.string.spacepro_chat_copy_clip_label)
    val truncatedCopyNotice = stringResource(R.string.spacepro_chat_export_truncated_warning)
    LaunchedEffect(copiedRowId, copiedBadgeNonce) {
        if (copiedRowId != null) {
            kotlinx.coroutines.delay(2_500L)
            copiedRowId = null
        }
    }
    val draft = state.drafts[session.key].orEmpty()
    val composerGen = state.composerGenerations[session.key] ?: 0L
    val photos = state.pendingPhotos[session.key].orEmpty()
    val stagedPhotoIds = remember(photos) { photos.mapTo(HashSet()) { it.id } }
    val photosSending = state.sendingPhotos[session.key].orEmpty().size
    val sendGate = PhotoMessage.canSend(draft, photos)
    // Demo mode has no computer to send a photo to: no camera button there. One photo per message (#21529).
    val camera = photoActions?.takeIf {
        state.workspaceMode is WorkspaceMode.Live &&
            photos.size + photosSending < PhotoSizingPolicy.MAX_PHOTOS_PER_MESSAGE
    }
    val speaker = if (session.assistant) stringResource(R.string.spacepro_app_name)
        else session.agentLabel.takeIf(String::isNotBlank) ?: session.displayTitle
    val computerName = state.machineById[session.machineId]?.displayName
    val dictatingHere = state.activeDictationSessionKey == session.key &&
        state.activeDictationOwner == dictationOwner
    val dictationLockedElsewhere = state.activeDictationSessionKey == session.key && !dictatingHere
    val listState = rememberLazyListState()
    val coroutineScope = rememberCoroutineScope()
    val hasOlderHeader = transcriptPagingActions != null &&
        itemsLoad != null &&
        (itemsLoad.hasOlder || itemsLoad.loadingOlder)
    val pinnedToBottom by remember(listState) {
        derivedStateOf {
            val layout = listState.layoutInfo
            val lastVisible = layout.visibleItemsInfo.lastOrNull()
            SpatialFollowBottomPolicy.isNearBottom(
                totalCount = layout.totalItemsCount,
                lastVisibleIndex = lastVisible?.index,
                lastVisibleBottomPx = lastVisible?.let { it.offset + it.size },
                viewportEndPx = layout.viewportEndOffset,
            )
        }
    }
    val bottomPinTracker = remember(session.key) { SpatialBottomPinTracker(initialPinned = true) }
    var stickToBottom by remember(session.key) { mutableStateOf(true) }
    LaunchedEffect(session.key, listState) {
        bottomPinTracker.reset(pinned = true)
        snapshotFlow { listState.isScrollInProgress to pinnedToBottom }.collect { (scrolling, nearBottom) ->
            stickToBottom = bottomPinTracker.onScrollStateSample(
                isScrollInProgress = scrolling,
                isNearBottom = nearBottom,
            )
        }
    }
    var contentExpansionRev by remember(session.key) { mutableIntStateOf(0) }
    var previousTail by remember { mutableStateOf<ScrollTailFingerprint?>(null) }
    val currentTail = remember(session.key, timelineItems, rows, chunkWarmEpoch, contentExpansionRev) {
        val lastRow = rows.lastOrNull()
        val tailLength = when (lastRow) {
            is TranscriptRow.MessageRow -> lastRow.text.length
            is TranscriptRow.ToolGroupRow -> lastRow.steps.size
            null -> 0
        }
        val firstItem = timelineItems.firstOrNull()
        val lastItem = timelineItems.lastOrNull()
        val tailBlocksResolved = if (lastItem is TimelineListItem.MessageSlice && !lastItem.blocks.isNullOrEmpty()) 1 else 0
        val expansionSum = chunkWarmEpoch + contentExpansionRev
        ScrollTailFingerprint(
            sessionKey = session.key,
            itemCount = timelineItems.size,
            tailLength = tailLength,
            tailId = lastItem?.key.orEmpty(),
            tailRevision = (expansionSum shl 1) or tailBlocksResolved,
            headId = firstItem?.key.orEmpty(),
        )
    }
    val unreadTracker = remember(session.key) { SpatialUnreadTailTracker() }
    var unreadTailCount by remember(session.key) { mutableIntStateOf(0) }
    val initialScrollSettled = previousTail?.let { it.sessionKey == session.key && it.itemCount > 0 } == true
    LaunchedEffect(session.key, rows, pinnedToBottom, initialScrollSettled) {
        unreadTailCount = unreadTracker.onUpdate(
            sessionKey = session.key,
            rows = rows,
            isPinnedToBottom = pinnedToBottom || !initialScrollSettled,
        )
    }

    val highlightedTarget = state.highlightedMessageTarget?.takeIf { it.sessionKey == session.key }
    val latestTimelineForHighlight by rememberUpdatedState(timelineItems)
    val latestHasOlderHeaderForHighlight by rememberUpdatedState(hasOlderHeader)
    LaunchedEffect(highlightedTarget) {
        if (highlightedTarget == null) return@LaunchedEffect
        val clearJob = launch {
            kotlinx.coroutines.delay(3_500L)
            onClearHighlightedMessage?.invoke()
        }
        try {
            val resolvedIndex = snapshotFlow {
                val idx = latestTimelineForHighlight.indexOfFirst {
                    it is TimelineListItem.MessageSlice && highlightedTarget.matches(it.row)
                }
                if (idx >= 0) {
                    SpatialTranscriptPagingModel.listIndexForTimelineRow(idx, latestHasOlderHeaderForHighlight)
                } else {
                    -1
                }
            }.first { it >= 0 }
            listState.animateScrollToItem(resolvedIndex)
            clearJob.join()
        } finally {
            clearJob.cancel()
        }
    }

    LaunchedEffect(currentTail) {
        if (highlightedTarget == null &&
            SpatialFollowBottomPolicy.shouldAutoScroll(stickToBottom || pinnedToBottom, previousTail, currentTail)
        ) {
            val lastIdx = SpatialTranscriptPagingModel.lastListIndex(timelineItems.size, hasOlderHeader)
            listState.scrollToItem(lastIdx)
            withFrameNanos {}
            val layout = listState.layoutInfo
            val lastInfo = layout.visibleItemsInfo.lastOrNull { it.index == lastIdx }
            if (lastInfo != null) {
                val overflow = SpatialFollowBottomPolicy.bottomOverflowPx(
                    lastItemBottomPx = lastInfo.offset + lastInfo.size,
                    viewportEndPx = layout.viewportEndOffset,
                )
                if (overflow > 0) {
                    listState.scrollBy(overflow.toFloat())
                }
            }
        }
        if (currentTail.itemCount > 0) {
            previousTail = currentTail
        }
    }

    BoxWithConstraints(modifier = Modifier.fillMaxSize()) {
        val starredDrawerMaxHeight = (maxHeight * 0.42f).coerceIn(180.dp, 260.dp)
        val swarmPanelMaxHeight = (maxHeight * 0.60f).coerceIn(260.dp, 460.dp)
        Column(
            modifier = Modifier
                .fillMaxSize()
                .padding(start = 24.dp, end = 24.dp, bottom = 24.dp),
            verticalArrangement = Arrangement.spacedBy(SpatialTokens.GapMin),
        ) {
            if (starredActions != null) {
                SpatialStarredRecallStrip(
                    starredState = state.starredMessages,
                    actions = starredActions,
                    maxDrawerHeight = starredDrawerMaxHeight,
                )
            }
            if (swarmBoardActions != null) {
                SpatialSwarmBoardStripAndPanel(
                    session = session,
                    swarmState = state.swarmBoard,
                    actions = swarmBoardActions,
                    maxPanelHeight = swarmPanelMaxHeight,
                )
            }
            val showsItemsError = itemsLoad != null && itemsLoad.errorKind != null && (rawItems.isEmpty() || !itemsLoad.anchored)
            if (showsItemsError) {
                SpatialItemsLoadErrorBanner(
                    loadState = itemsLoad,
                    onRetry = { onRetryItems?.invoke(session.key) },
                )
            }
            if (timelineItems.isEmpty()) {
                Box(
                    modifier = Modifier.weight(1f).fillMaxWidth(),
                    contentAlignment = Alignment.Center,
                ) {
                    if (!showsItemsError) {
                        Column(
                            horizontalAlignment = Alignment.CenterHorizontally,
                            verticalArrangement = Arrangement.spacedBy(SpatialTokens.GapMin),
                        ) {
                            SessionMark(R.drawable.ic_lucide_messages_square)
                            Text(speaker, style = spatialTitleStyle(), color = PicoTheme.colorScheme.labelPrimary)
                            Text(
                                stringResource(if (session.canSend) R.string.spacepro_empty_chat else R.string.spacepro_no_messages),
                                style = spatialBodyStyle(),
                                color = PicoTheme.colorScheme.labelSecondary,
                            )
                            if (session.assistant && session.canSend) {
                                val quickPrompts = listOf(
                                    stringResource(R.string.spacepro_quick_prompt_brief),
                                    stringResource(R.string.spacepro_quick_prompt_pending),
                                    stringResource(R.string.spacepro_quick_prompt_agents),
                                )
                                Row(
                                    horizontalArrangement = Arrangement.spacedBy(SpatialTokens.GapCozy),
                                    verticalAlignment = Alignment.CenterVertically,
                                ) {
                                    quickPrompts.forEach { prompt ->
                                        Button(
                                            onClick = { onSendQuickPrompt(session.key, prompt) },
                                            size = ButtonDefaults.Regular,
                                            modifier = Modifier.spatialCompactHitTarget(),
                                            colors = ButtonDefaults.buttonColors(
                                                containerColor = palette.controlFill,
                                                contentColor = palette.primaryInk,
                                            ),
                                        ) {
                                            Text(prompt, style = spatialMetaStyle(), maxLines = 1)
                                        }
                                    }
                                }
                            }
                        }
                    }
                }
            } else {
                LazyColumn(
                    state = listState,
                    modifier = Modifier.weight(1f).fillMaxWidth(),
                ) {
                    if (hasOlderHeader) {
                        item(key = SPATIAL_OLDER_HISTORY_HEADER_KEY) {
                            SpatialOlderHistoryHeader(
                                loadState = itemsLoad,
                                onLoadOlder = { transcriptPagingActions.onLoadOlder(session.key) },
                            )
                        }
                    }
                    items(timelineItems, key = { it.key }) { item ->
                        val topGap = if (item.continuesPrevious) 0.dp else SpatialTokens.GapMin
                        Box(modifier = Modifier.fillMaxWidth().padding(top = topGap)) {
                            when (item) {
                                is TimelineListItem.MessageSlice -> {
                                    val starSource = if (starredActions != null && state.starredMessages.supported) {
                                        persona.spacepro.state.SpatialStarredMessagesModel.sourceForRow(session, item.row)
                                    } else null
                                    val itemId = item.row.itemId
                                    val isExpandingFull = itemId != null && itemsLoad != null && itemId in itemsLoad.expandingItemIds
                                    val expandError = itemId?.let { itemsLoad?.itemExpandErrorsById?.get(it) }
                                    ChatBubbleRow(
                                        sessionKey = session.key,
                                        row = item.row,
                                        blocks = item.blocks,
                                        segmentText = item.segmentText,
                                        awaitingWarm = item.awaitingWarm,
                                        isFirstChunk = item.chunkIndex == 0,
                                        isLastChunk = item.chunkIndex == item.totalChunks - 1,
                                        highlighted = highlightedTarget != null && highlightedTarget.matches(item.row),
                                        starSource = starSource,
                                        starredState = state.starredMessages,
                                        onToggleStar = starredActions?.let { actions ->
                                            { actions.onToggleStar(session, item.row, speaker) }
                                        },
                                        copied = copiedRowId == item.row.stableId,
                                        onCopyMessage = if (item.row.optimisticStatus == null && item.row.text.isNotBlank()) {
                                            {
                                                val safeCopy = SpatialTranscriptActionsModel.prepareCopyText(
                                                    row = item.row,
                                                    truncatedNotice = truncatedCopyNotice,
                                                )
                                                if (copySensitiveToClipboard(context, copyClipLabel, safeCopy)) {
                                                    copiedRowId = item.row.stableId
                                                    copiedBadgeNonce++
                                                }
                                            }
                                        } else {
                                            null
                                        },
                                        expandingFullItem = isExpandingFull,
                                        expandFullItemError = expandError,
                                        onExpandFullItem = if (transcriptPagingActions != null && itemId != null) {
                                            { transcriptPagingActions.onExpandFullItem(session.key, itemId) }
                                        } else {
                                            null
                                        },
                                        onLoadChatImage = onLoadChatImage,
                                        onOpenLightbox = { bitmap -> lightboxBitmap = bitmap },
                                        onAsyncLayoutExpanded = { contentExpansionRev++ },
                                    )
                                }
                                is TimelineListItem.ToolGroup -> CollapsedToolsRow(
                                    row = item.row,
                                    expanded = item.row.stableId in state.expandedToolGroups,
                                    onToggle = { onToggleToolGroup(item.row.stableId) },
                                )
                            }
                        }
                    }
                }
                SpatialJumpToLatestPill(
                    visible = initialScrollSettled && !pinnedToBottom,
                    unreadCount = unreadTailCount,
                    onJumpToLatest = {
                        coroutineScope.launch {
                            val targetIdx = SpatialTranscriptPagingModel.lastListIndex(timelineItems.size, hasOlderHeader)
                            listState.animateScrollToItem(targetIdx)
                            withFrameNanos {}
                            val layout = listState.layoutInfo
                            val lastInfo = layout.visibleItemsInfo.lastOrNull { it.index == targetIdx }
                            if (lastInfo != null) {
                                val overflow = SpatialFollowBottomPolicy.bottomOverflowPx(
                                    lastItemBottomPx = lastInfo.offset + lastInfo.size,
                                    viewportEndPx = layout.viewportEndOffset,
                                )
                                if (overflow > 0) {
                                    listState.scrollBy(overflow.toFloat())
                                }
                            }
                            bottomPinTracker.reset(pinned = true)
                            stickToBottom = true
                        }
                    },
                    modifier = Modifier.fillMaxWidth(),
                )
            }

            if (session.canSend) {
                SessionComposer(
                    sessionKey = session.key,
                    value = draft,
                    placeholder = composerPlaceholder,
                    recipient = speaker,
                    isAssistant = session.assistant,
                    computerName = computerName?.takeUnless { session.assistant },
                    dictating = dictatingHere,
                    dictationLockedElsewhere = dictationLockedElsewhere,
                    voiceCaptureToken = if (dictatingHere) state.voiceState.captureToken.takeIf { it > 0L } else null,
                    voiceStatus = state.voiceState.status,
                    voiceMeterFlow = voiceMeterFlow,
                    onStartDictation = onStartDictation,
                    onStopDictation = onStopDictation,
                    onCancelDictation = onCancelDictation,
                    sendGate = sendGate,
                    photos = photos.takeIf { photoActions != null }.orEmpty(),
                    onAttachPhoto = camera?.let { actions -> { if (!dictationLockedElsewhere) actions.onAttach(session.key) } },
                    onRemovePhoto = { id -> if (!dictationLockedElsewhere && photoActions != null) photoActions.onRemove(session.key, id) },
                    onRetryPhoto = { id -> if (!dictationLockedElsewhere && photoActions != null) photoActions.onRetry(session.key, id) },
                    savedPrompts = state.savedPrompts,
                    savedPromptActions = savedPromptActions.takeIf { session.assistant },
                    onChange = { onUpdateDraft(session.key, it) },
                    onSend = { onSendMessage(session.key, draft, stagedPhotoIds, composerGen) },
                )
            } else {
                Text(stringResource(R.string.spacepro_read_only_session), style = spatialMetaStyle(),
                    color = PicoTheme.colorScheme.labelSecondary, modifier = Modifier.padding(SpatialTokens.GapMin))
            }
        }

        lightboxBitmap?.let { bitmap ->
            SpatialImageLightbox(
                bitmap = bitmap,
                onDismiss = { lightboxBitmap = null },
            )
        }
    }
}

@Composable
private fun SessionComposer(
    sessionKey: SessionKey,
    value: String,
    placeholder: String,
    recipient: String,
    isAssistant: Boolean,
    computerName: String?,
    dictating: Boolean,
    dictationLockedElsewhere: Boolean = false,
    voiceCaptureToken: Long?,
    voiceStatus: persona.spacepro.state.VoiceCaptureStatus,
    voiceMeterFlow: StateFlow<VoiceMeterFrame>,
    onStartDictation: ((View?) -> Long)?,
    onStopDictation: ((sendNow: Boolean, captureToken: Long?) -> Unit)?,
    onCancelDictation: ((captureToken: Long?) -> Unit)?,
    sendGate: SendGate,
    photos: List<PendingPhoto>,
    onAttachPhoto: (() -> Unit)?,
    onRemovePhoto: (String) -> Unit,
    onRetryPhoto: (String) -> Unit,
    savedPrompts: persona.spacepro.state.SpatialSavedPromptsState = persona.spacepro.state.SpatialSavedPromptsState(),
    savedPromptActions: SavedPromptActions? = null,
    onChange: (String) -> Unit,
    onSend: () -> Unit,
) {
    val palette = LocalSpatialPalette.current
    val hostView = LocalView.current
    val fieldFocusRequester = remember { FocusRequester() }
    val confirmHaptic = rememberSpatialConfirmHaptic()
    val playSound = rememberSpatialAudioFeedback()
    val canSend = sendGate == SendGate.Ready
    val ink = PicoTheme.colorScheme.labelPrimary
    val secondary = PicoTheme.colorScheme.labelSecondary
    val sendDesc = stringResource(R.string.spacepro_send)
    // Keep the hold-tracking mic mounted during hold-to-talk so releasing or dragging left works reliably.
    var holdDictating by remember(sessionKey) { mutableStateOf(false) }
    var promptsPaletteOpen by remember(sessionKey) { mutableStateOf(false) }
    // Bind disposal to the originating session's stop callback so switching Agent chats directly (A -> B)
    // never invokes B's session-guarded callback with A's capture token during A's DisposableEffect.onDispose.
    val composerStopRef = remember(sessionKey) { arrayOf(onStopDictation) }
    composerStopRef[0] = onStopDictation
    val ownedCaptureToken = remember(sessionKey) { mutableStateOf<Long?>(null) }
    val seenDictatingForOwned = remember(sessionKey) { mutableStateOf(false) }
    val tokenSnapshot = remember(sessionKey) { mutableStateOf<Long?>(null) }
    androidx.compose.runtime.SideEffect {
        if (dictating) {
            tokenSnapshot.value = voiceCaptureToken
            val owned = ownedCaptureToken.value
            if (owned != null) {
                if (voiceCaptureToken == null || voiceCaptureToken == owned) {
                    seenDictatingForOwned.value = true
                } else {
                    ownedCaptureToken.value = null
                    seenDictatingForOwned.value = false
                }
            }
        } else {
            tokenSnapshot.value = null
            if (seenDictatingForOwned.value) {
                ownedCaptureToken.value = null
                seenDictatingForOwned.value = false
            }
        }
    }
    val showSavedPrompts = isAssistant && savedPrompts.supported && savedPromptActions != null

    // Never leave the microphone hot when navigating away, switching tabs, or closing a detached window
    // (even on rapid disposal before a recomposition SideEffect), while ensuring disposing a mirrored Chat
    // composer never stops dictation owned by another window.
    DisposableEffect(sessionKey) {
        onDispose {
            val owned = ownedCaptureToken.value
            if (owned != null && (tokenSnapshot.value == null || tokenSnapshot.value == owned)) {
                ownedCaptureToken.value = null
                seenDictatingForOwned.value = false
                composerStopRef[0]?.invoke(false, owned)
            }
        }
    }
    LaunchedEffect(dictating) {
        if (dictating) promptsPaletteOpen = false
        if (!dictating) holdDictating = false
    }

    Box(modifier = Modifier.fillMaxWidth(), contentAlignment = Alignment.Center) {
        Column(
            modifier = Modifier
                .widthIn(max = SpatialTokens.ReadingWidth)
                .fillMaxWidth()
                .adaptiveGlassSurface(
                    fill = palette.floatingGlass,
                    rim = palette.rimLight,
                    radius = SpatialTokens.WindowRadius,
                    elevation = 4.dp,
                )
                .padding(horizontal = SpatialTokens.GapMin, vertical = SpatialTokens.ComposerInset),
        ) {
            if (isAssistant && savedPrompts.supported && savedPromptActions != null) {
                SpatialSavedPromptsPalette(
                    visible = promptsPaletteOpen && !dictating,
                    sessionKey = sessionKey,
                    promptsState = savedPrompts,
                    currentDraft = value,
                    actions = savedPromptActions,
                    onInsertPrompt = { promptText ->
                        val nextDraft = persona.spacepro.state.SpatialSavedPromptsModel.insertPromptIntoDraft(value, promptText)
                        onChange(nextDraft)
                        promptsPaletteOpen = false
                    },
                )
            }
            if (photos.isNotEmpty()) {
                LazyRow(
                    modifier = Modifier.fillMaxWidth().padding(top = SpatialTokens.ComposerInset),
                    horizontalArrangement = Arrangement.spacedBy(SpatialTokens.GapMin),
                ) {
                    items(photos, key = { it.id }) { photo ->
                        PendingPhotoTile(
                            photo = photo,
                            onRemove = { onRemovePhoto(photo.id) },
                            onRetry = { onRetryPhoto(photo.id) },
                        )
                    }
                }
            }
            BasicTextField(
                value = value,
                onValueChange = { nextValue ->
                    // Keep the field's InputConnection live for PICO IME voice handoff while locking out
                    // manual text edits during active inline dictation so visible & finalized text never diverge.
                    if (!dictating && !dictationLockedElsewhere) onChange(nextValue)
                },
                modifier = Modifier
                    .fillMaxWidth()
                    .heightIn(min = SpatialTokens.CompactHitMin)
                    .focusRequester(fieldFocusRequester)
                    .spatialControlFocus()
                    .semantics { contentDescription = placeholder },
                textStyle = spatialBodyStyle().copy(color = ink),
                cursorBrush = SolidColor(palette.accent),
                maxLines = 4,
                keyboardOptions = KeyboardOptions(imeAction = ImeAction.Send),
                keyboardActions = KeyboardActions(
                    onSend = {
                        if (canSend && !dictationLockedElsewhere) {
                            if (dictating) {
                                holdDictating = false
                                onStopDictation?.invoke(true, voiceCaptureToken)
                            } else {
                                onSend()
                            }
                        }
                    },
                ),
                decorationBox = { field ->
                    Box(
                        modifier = Modifier.padding(horizontal = SpatialTokens.ComposerInset, vertical = SpatialTokens.GapCozy),
                        contentAlignment = Alignment.CenterStart,
                    ) {
                        if (value.isEmpty()) Text(placeholder, style = spatialBodyStyle(), color = secondary)
                        field()
                    }
                },
            )
            if (dictating && !holdDictating && onStopDictation != null && onCancelDictation != null) {
                // Canonical WeChat / Persona DictationBar morphing in-place over the action row on tap.
                SpatialInlineDictationBar(
                    status = voiceStatus,
                    meterFlow = voiceMeterFlow,
                    canSend = canSend,
                    onCancel = { onCancelDictation(voiceCaptureToken) },
                    onStopKeep = { onStopDictation(false, voiceCaptureToken) },
                    onSend = { onStopDictation(true, voiceCaptureToken) },
                )
            } else {
                Row(
                    modifier = Modifier.fillMaxWidth().padding(start = SpatialTokens.ComposerInset),
                    horizontalArrangement = Arrangement.spacedBy(SpatialTokens.GapCozy),
                    verticalAlignment = Alignment.CenterVertically,
                ) {
                    if (holdDictating) {
                        StatusDot(color = palette.dangerAccent, size = 8.dp)
                        SpatialWaveformCanvas(
                            meterFlow = voiceMeterFlow,
                            active = dictating,
                            modifier = Modifier.weight(1f).heightIn(min = 36.dp, max = 36.dp),
                        )
                    } else {
                        SpatialLeadingIcon(
                            if (isAssistant) R.drawable.ic_lucide_message_circle else R.drawable.ic_lucide_terminal,
                            tint = secondary,
                        )
                        val contextLabel = listOfNotNull(recipient, computerName).joinToString(" · ")
                        Text(
                            contextLabel,
                            style = spatialMetaStyle(),
                            color = secondary,
                            modifier = Modifier.weight(1f),
                            maxLines = 1,
                            overflow = TextOverflow.Ellipsis,
                        )
                        if (showSavedPrompts && !dictating) {
                            SpatialSavedPromptsTogglePill(
                                expanded = promptsPaletteOpen,
                                count = savedPrompts.prompts.size,
                                onToggle = { promptsPaletteOpen = !promptsPaletteOpen },
                            )
                        }
                        if (onAttachPhoto != null) {
                            SpatialSecondaryIconButton(onClick = onAttachPhoto, modifier = Modifier.spatialIconTarget()) {
                                SpatialLeadingIcon(
                                    R.drawable.ic_spacepro_camera,
                                    contentDescription = stringResource(R.string.spacepro_attach_photo),
                                    tint = secondary,
                                )
                            }
                        }
                    }
                    if (onStartDictation != null && onStopDictation != null && onCancelDictation != null) {
                        SpatialDictationMicButton(
                            onTap = {
                                if (dictationLockedElsewhere) return@SpatialDictationMicButton
                                holdDictating = false
                                val _ = runCatching { fieldFocusRequester.requestFocus() }
                                val started = onStartDictation(hostView)
                                if (started > 0L) {
                                    ownedCaptureToken.value = started
                                    seenDictatingForOwned.value = false
                                }
                            },
                            onHoldStart = {
                                if (dictationLockedElsewhere) return@SpatialDictationMicButton 0L
                                holdDictating = true
                                val _ = runCatching { fieldFocusRequester.requestFocus() }
                                val started = onStartDictation(hostView)
                                if (started > 0L) {
                                    ownedCaptureToken.value = started
                                    seenDictatingForOwned.value = false
                                }
                                started
                            },
                            onHoldEnd = { cancelled, gestureToken ->
                                holdDictating = false
                                // Never fall back to a newer active capture token when the hold gesture failed to start.
                                val targetToken = gestureToken ?: return@SpatialDictationMicButton
                                if (ownedCaptureToken.value == targetToken) {
                                    ownedCaptureToken.value = null
                                    seenDictatingForOwned.value = false
                                }
                                if (cancelled) onCancelDictation(targetToken) else onStopDictation(false, targetToken)
                            },
                        )
                    }
                    val regularSendEnabled = canSend && !dictating && !dictationLockedElsewhere
                    Box(
                        modifier = Modifier
                            .spatialIconTarget()
                            .clip(CircleShape)
                            .background(if (regularSendEnabled) palette.accent else palette.controlFill)
                            .spatialControlFocus(SpatialTokens.PillRadius)
                            .spatialHoverEffect()
                            .clickable(enabled = regularSendEnabled, role = Role.Button) {
                                confirmHaptic()
                                playSound(SpatialSoundCue.Success)
                                onSend()
                            }
                            .semantics { contentDescription = sendDesc },
                        contentAlignment = Alignment.Center,
                    ) {
                        SpatialLeadingIcon(
                            R.drawable.ic_lucide_arrow_up,
                            tint = if (regularSendEnabled) Color.White else secondary,
                        )
                    }
                }
            }
        }
    }
}

internal const val MAX_LARGE_MARKDOWN_WARM_BATCH = 4
internal const val MAX_WARM_PLACEHOLDER_CHARS = 2_048

internal fun formatWarmPlaceholderText(raw: String): String =
    if (raw.length <= MAX_WARM_PLACEHOLDER_CHARS) raw else raw.substring(0, MAX_WARM_PLACEHOLDER_CHARS) + "…"

internal suspend fun warmLargeMarkdownBatch(
    pending: List<PendingLargeMarkdownItem>,
    memo: SpatialConversationChunkMemo,
    dispatcher: kotlinx.coroutines.CoroutineDispatcher = Dispatchers.Default,
    maxBatchSize: Int = MAX_LARGE_MARKDOWN_WARM_BATCH,
): Int {
    if (pending.isEmpty()) return 0
    val batch = pending.take(maxBatchSize.coerceAtLeast(1))
    val warmed = withContext(dispatcher) {
        val out = ArrayList<Pair<PendingLargeMarkdownItem, List<List<SpatialMarkdownBlock>>>>(batch.size)
        for (item in batch) {
            currentCoroutineContext().ensureActive()
            val chunks = SpatialMarkdownParser.parseAndChunkForDisplay(
                raw = item.text,
                streaming = false,
                checkActive = currentCoroutineContext()::ensureActive,
            )
            out += item to chunks
        }
        out
    }
    for ((item, chunks) in warmed) {
        memo.put(
            stableId = item.stableId,
            text = item.text,
            chunks = chunks,
            priority = item.rowPriority,
            budgetLimitBytes = memo.warmBudgetBytes,
        )
    }
    return warmed.size
}

internal sealed interface TimelineListItem {
    val key: String
    val continuesPrevious: Boolean

    data class MessageSlice(
        val row: TranscriptRow.MessageRow,
        val blocks: List<SpatialMarkdownBlock>?,
        val chunkIndex: Int,
        val totalChunks: Int,
        val awaitingWarm: Boolean = false,
        val segmentText: String? = null,
    ) : TimelineListItem {
        override val key: String = if (totalChunks <= 1) row.stableId else "${row.stableId}#chunk$chunkIndex"
        override val continuesPrevious: Boolean = chunkIndex > 0
    }

    data class ToolGroup(val row: TranscriptRow.ToolGroupRow) : TimelineListItem {
        override val key: String = row.stableId
        override val continuesPrevious: Boolean = false
    }
}

internal data class PendingLargeMarkdownItem(
    val stableId: String,
    val text: String,
    val rowPriority: Int,
)

internal data class TimelineFlattenResult(
    val items: List<TimelineListItem>,
    val pendingLargeFinalized: List<PendingLargeMarkdownItem> = emptyList(),
)

/**
 * Keeps [TranscriptRow.MessageRow.text] instance identity stable across streaming re-projections
 * (e.g., when [projectTranscriptRows] trims untrimmed assistant messages into fresh [String] instances),
 * while holding references ONLY to the active frame's rows.
 */
internal class TranscriptRowTextStabilizer {
    private var previousById: Map<String, String> = emptyMap()

    fun stabilize(rows: List<TranscriptRow>): List<TranscriptRow> {
        if (rows.isEmpty()) {
            previousById = emptyMap()
            return rows
        }
        val nextById = HashMap<String, String>(rows.size)
        var changed = false
        val out = ArrayList<TranscriptRow>(rows.size)
        for (row in rows) {
            if (row is TranscriptRow.MessageRow) {
                val prev = previousById[row.stableId]
                val stableText = if (prev != null && (prev === row.text || (prev.length == row.text.length && prev == row.text))) {
                    prev
                } else {
                    row.text
                }
                nextById[row.stableId] = stableText
                if (stableText !== row.text) {
                    out += row.copy(text = stableText)
                    changed = true
                } else {
                    out += row
                }
            } else {
                out += row
            }
        }
        previousById = nextById
        return if (changed) out else rows
    }
}

/**
 * Per-conversation priority-protected bounded memo for finalized chunked Markdown rows:
 * - Preserves exact `===` chunk slice refs across >256 messages without thrashing the global 256-entry LRU.
 * - Priority eviction (`entry.priority < incomingPriority`) prevents sequential-scan thrashing under byte pressure,
 *   retaining the newest / highest-priority rows at full capacity rather than dropping to 0% reuse.
 * - Tracks failed admissions using collision-resistant SHA-256 digests + non-retaining `WeakReference<String>`
 *   exact-match tokens (zero retained message bodies, zero re-hashing on unchanged or re-instanced strings while
 *   the prior instance is still live, and at most one shared SHA-256 fallback across rejection + segment caches
 *   if GC collected the prior string).
 */
internal class SpatialConversationChunkMemo(
    val maxEntries: Int = 1024,
    val maxBytes: Long = 8L * 1024L * 1024L,
) {
    private data class Entry(
        val text: String,
        val chunks: List<List<SpatialMarkdownBlock>>,
        val bytes: Long,
        var priority: Int,
    )

    private class ContentToken(
        val length: Int,
        val sha256: ByteArray,
        var lastMatchedRef: WeakReference<String>,
    ) {
        fun matches(
            text: String,
            digestProvider: () -> ByteArray,
        ): Boolean {
            val prev = lastMatchedRef.get()
            if (prev === text) return true
            if (length != text.length) return false
            if (prev != null) {
                if (prev == text) {
                    lastMatchedRef = WeakReference(text)
                    return true
                }
                return false
            }
            if (sha256.contentEquals(digestProvider())) {
                lastMatchedRef = WeakReference(text)
                return true
            }
            return false
        }
    }

    private class RejectedEntry(
        val token: ContentToken,
        val actualBytes: Long,
    )

    private class FallbackSegmentsEntry(
        val token: ContentToken,
        val segments: List<String>,
        val bytes: Long,
    )

    private val entries = HashMap<String, Entry>(64)
    private val rejectedEntries = HashMap<String, RejectedEntry>()
    private val fallbackSegments = LinkedHashMap<String, FallbackSegmentsEntry>(8, 0.75f, true)
    private var totalBytes = 0L
    private var fallbackSegmentsBytes = 0L
    private var digestCount = 0

    private fun computeDigest(text: String): ByteArray {
        digestCount++
        return sha256Digest(text)
    }

    val warmBudgetBytes: Long
        get() = ((maxBytes * 3L) / 4L).coerceAtLeast(1L)

    fun get(stableId: String, text: String, priority: Int = Int.MIN_VALUE): List<List<SpatialMarkdownBlock>>? {
        val entry = entries[stableId] ?: return null
        if (entry.text !== text && entry.text != text) return null
        if (priority != Int.MIN_VALUE) {
            entry.priority = priority
        }
        return entry.chunks
    }

    fun bytesOf(stableId: String, text: String): Long {
        val entry = entries[stableId] ?: return 0L
        return if (entry.text === text || entry.text == text) entry.bytes else 0L
    }

    fun rejectedActualBytes(stableId: String, text: String): Long? {
        val rejected = rejectedEntries[stableId] ?: return null
        return if (rejected.token.matches(text) { computeDigest(text) }) rejected.actualBytes else null
    }

    fun isAdmissionRejected(stableId: String, text: String): Boolean =
        rejectedActualBytes(stableId, text) != null

    /**
     * Returns a cached bounded segment projection for a non-admitted / oversized row so streaming
     * updates on other rows never re-segment or re-hash unchanged rejected history (even across
     * re-instanced [String] copies while the previous frame's string is live).
     */
    fun getOrCreateFallbackSegments(stableId: String, text: String): List<String> {
        val existing = fallbackSegments[stableId]
        if (existing != null) {
            if (existing.token.matches(text) { computeDigest(text) }) {
                return existing.segments
            }
            fallbackSegments.remove(stableId)?.let { fallbackSegmentsBytes -= it.bytes }
        }
        val computed = SpatialMarkdownChunker.splitRawIntoDisplaySegments(text)
        val segBytes = computed.sumOf { 48L + it.length.toLong() * 2L }.coerceAtLeast(64L)
        if (segBytes <= MAX_FALLBACK_SEGMENTS_BYTES) {
            val sharedToken = rejectedEntries[stableId]
                ?.token
                ?.takeIf { it.matches(text) { computeDigest(text) } }
                ?: ContentToken(
                    length = text.length,
                    sha256 = computeDigest(text),
                    lastMatchedRef = WeakReference(text),
                )
            fallbackSegments[stableId] = FallbackSegmentsEntry(
                token = sharedToken,
                segments = computed,
                bytes = segBytes,
            )
            fallbackSegmentsBytes += segBytes
            val iter = fallbackSegments.entries.iterator()
            while ((fallbackSegments.size > MAX_FALLBACK_SEGMENTS_ENTRIES || fallbackSegmentsBytes > MAX_FALLBACK_SEGMENTS_BYTES) && iter.hasNext()) {
                val eldest = iter.next()
                if (eldest.key == stableId && fallbackSegments.size == 1) break
                fallbackSegmentsBytes -= eldest.value.bytes
                iter.remove()
            }
        }
        return computed
    }

    fun put(
        stableId: String,
        text: String,
        chunks: List<List<SpatialMarkdownBlock>>,
        priority: Int = 0,
        budgetLimitBytes: Long = maxBytes,
    ): Boolean {
        val effectiveBudget = budgetLimitBytes.coerceIn(1L, maxBytes)
        val bytes = SpatialMarkdownParser.estimateChunkedBlocksMemoryBytes(text.length, chunks)
        val existing = entries[stableId]
        val existingBytes = existing?.bytes ?: 0L
        val baseTotalBytes = totalBytes - existingBytes
        val baseSize = if (existing != null) entries.size - 1 else entries.size

        if (bytes > effectiveBudget) {
            if (existing != null) {
                entries.remove(stableId)
                totalBytes -= existingBytes
            }
            recordRejection(stableId, text, bytes)
            return false
        }

        // Atomic signed preflight: compute exact eviction plan BEFORE mutating `entries`,
        // guaranteeing 0 partial evictions whenever admission cannot fit within `effectiveBudget`.
        val victims = ArrayList<String>()
        if (baseSize >= maxEntries || baseTotalBytes + bytes > effectiveBudget) {
            val lowerCandidates = ArrayList<Pair<String, Entry>>()
            for ((k, e) in entries) {
                if (k != stableId && e.priority < priority) {
                    lowerCandidates += k to e
                }
            }
            lowerCandidates.sortBy { it.second.priority }
            var projectedBytes = baseTotalBytes
            var projectedSize = baseSize
            for ((k, e) in lowerCandidates) {
                if (projectedSize < maxEntries && projectedBytes + bytes <= effectiveBudget) break
                victims += k
                projectedBytes -= e.bytes
                projectedSize--
            }
            if (projectedSize >= maxEntries || projectedBytes + bytes > effectiveBudget) {
                recordRejection(stableId, text, bytes)
                return false
            }
        }

        if (existing != null) {
            entries.remove(stableId)
            totalBytes -= existingBytes
        }
        for (victimKey in victims) {
            entries.remove(victimKey)?.let { totalBytes -= it.bytes }
        }
        rejectedEntries.remove(stableId)
        fallbackSegments.remove(stableId)?.let { fallbackSegmentsBytes -= it.bytes }
        entries[stableId] = Entry(text = text, chunks = chunks, bytes = bytes, priority = priority)
        totalBytes += bytes
        return true
    }

    private fun recordRejection(stableId: String, text: String, actualBytes: Long) {
        val existing = rejectedEntries[stableId]
        if (existing != null && existing.token.matches(text) { computeDigest(text) }) {
            if (existing.actualBytes != actualBytes) {
                rejectedEntries[stableId] = RejectedEntry(
                    token = existing.token,
                    actualBytes = actualBytes,
                )
            }
            return
        }
        val reusedToken = fallbackSegments[stableId]
            ?.token
            ?.takeIf { it.matches(text) { computeDigest(text) } }
            ?: ContentToken(
                length = text.length,
                sha256 = computeDigest(text),
                lastMatchedRef = WeakReference(text),
            )
        rejectedEntries[stableId] = RejectedEntry(
            token = reusedToken,
            actualBytes = actualBytes,
        )
    }

    fun retainAndInvalidate(activeTexts: Map<String, String>) {
        if (entries.isNotEmpty()) {
            val iter = entries.entries.iterator()
            while (iter.hasNext()) {
                val (key, entry) = iter.next()
                val activeText = activeTexts[key]
                if (activeText == null || (activeText !== entry.text && activeText != entry.text)) {
                    totalBytes -= entry.bytes
                    iter.remove()
                }
            }
        }
        // Cache at most one computed digest per key across rejectedEntries + fallbackSegments if GC cleared WeakRef.
        var perKeyDigests: HashMap<String, ByteArray>? = null
        fun digestOnce(key: String, text: String): ByteArray {
            val map = perKeyDigests ?: HashMap<String, ByteArray>(4).also { perKeyDigests = it }
            return map.getOrPut(key) { computeDigest(text) }
        }
        if (rejectedEntries.isNotEmpty()) {
            val iter = rejectedEntries.entries.iterator()
            while (iter.hasNext()) {
                val (key, rejected) = iter.next()
                val activeText = activeTexts[key]
                if (activeText == null || !rejected.token.matches(activeText) { digestOnce(key, activeText) }) {
                    iter.remove()
                }
            }
        }
        if (fallbackSegments.isNotEmpty()) {
            val iter = fallbackSegments.entries.iterator()
            while (iter.hasNext()) {
                val (key, segEntry) = iter.next()
                val activeText = activeTexts[key]
                if (activeText == null || !segEntry.token.matches(activeText) { digestOnce(key, activeText) }) {
                    fallbackSegmentsBytes -= segEntry.bytes
                    iter.remove()
                }
            }
        }
    }

    internal fun sizeForTest(): Int = entries.size
    internal fun rejectedCountForTest(): Int = rejectedEntries.size
    internal fun totalBytesForTest(): Long = totalBytes
    internal fun fallbackSegmentCacheSizeForTest(): Int = fallbackSegments.size
    internal fun digestCountForTest(): Int = digestCount
    internal fun clearWeakRefsForTest() {
        rejectedEntries.values.forEach { it.token.lastMatchedRef.clear() }
        fallbackSegments.values.forEach { it.token.lastMatchedRef.clear() }
    }

    companion object {
        internal const val DEFAULT_WARM_BUDGET_BYTES: Long = 6L * 1024L * 1024L
        private const val MAX_FALLBACK_SEGMENTS_ENTRIES = 8
        private const val MAX_FALLBACK_SEGMENTS_BYTES = 2L * 1024L * 1024L

        private fun sha256Digest(text: String): ByteArray =
            MessageDigest.getInstance("SHA-256").digest(text.toByteArray(Charsets.UTF_8))
    }
}

internal fun flattenTimelineItems(
    rows: List<TranscriptRow>,
    isStreamingTail: Boolean = false,
    finalizedMemo: SpatialConversationChunkMemo? = null,
): TimelineFlattenResult {
    if (rows.isEmpty()) {
        finalizedMemo?.retainAndInvalidate(emptyMap())
        return TimelineFlattenResult(emptyList())
    }
    val lastIdx = rows.lastIndex

    // Pass 1: prune deleted/mutated rows and plan newest-first background pre-warming within memo byte budget
    // using actual bytes for cached & previously-rejected rows so warming always terminates cleanly.
    val activeFinalizedTexts = if (finalizedMemo != null) HashMap<String, String>(rows.size) else null
    if (activeFinalizedTexts != null) {
        rows.forEachIndexed { rowIdx, row ->
            if (row is TranscriptRow.MessageRow && !row.isUser && row.text.isNotBlank()) {
                val streaming = isStreamingTail && rowIdx == lastIdx
                if (!streaming) {
                    activeFinalizedTexts[row.stableId] = row.text
                }
            }
        }
        finalizedMemo?.retainAndInvalidate(activeFinalizedTexts)
    }

    val warmBudget = finalizedMemo?.warmBudgetBytes ?: SpatialConversationChunkMemo.DEFAULT_WARM_BUDGET_BYTES
    val queuedWarmIds = HashSet<String>()
    var pendingLarge: MutableList<PendingLargeMarkdownItem>? = null
    var projectedTailBytes = 0L
    for (rowIdx in lastIdx downTo 0) {
        val row = rows[rowIdx] as? TranscriptRow.MessageRow ?: continue
        if (row.isUser || row.text.isBlank()) continue
        if (isStreamingTail && rowIdx == lastIdx) continue
        val memoBytes = finalizedMemo?.bytesOf(row.stableId, row.text) ?: 0L
        if (memoBytes > 0L) {
            projectedTailBytes += memoBytes
            continue
        }
        if (row.text.length < ASYNC_MARKDOWN_PARSE_THRESHOLD_CHARS) continue
        val rejectedBytes = finalizedMemo?.rejectedActualBytes(row.stableId, row.text)
        if (rejectedBytes != null) {
            projectedTailBytes += rejectedBytes
            continue
        }
        val globalChunks = SpatialMarkdownParser.peekChunkedCached(row.text)
        if (globalChunks != null) {
            projectedTailBytes += SpatialMarkdownParser.estimateChunkedBlocksMemoryBytes(row.text.length, globalChunks)
            continue
        }
        val estBytes = row.text.length.toLong() * 4L + 1024L
        if (projectedTailBytes + estBytes <= warmBudget) {
            projectedTailBytes += estBytes
            queuedWarmIds.add(row.stableId)
            val list = pendingLarge ?: mutableListOf<PendingLargeMarkdownItem>().also { pendingLarge = it }
            list.add(PendingLargeMarkdownItem(stableId = row.stableId, text = row.text, rowPriority = rowIdx))
        }
    }

    val out = ArrayList<TimelineListItem>(rows.size)
    rows.forEachIndexed { rowIdx, row ->
        when (row) {
            is TranscriptRow.ToolGroupRow -> out += TimelineListItem.ToolGroup(row)
            is TranscriptRow.MessageRow -> {
                if (row.isUser || row.text.isBlank()) {
                    out += TimelineListItem.MessageSlice(row, blocks = null, chunkIndex = 0, totalChunks = 1)
                } else {
                    val streaming = isStreamingTail && rowIdx == lastIdx
                    val chunks: List<List<SpatialMarkdownBlock>>? = if (streaming) {
                        SpatialMarkdownParser.parseAndChunkForDisplay(row.text, streaming = true)
                    } else {
                        val fromMemo = finalizedMemo?.get(row.stableId, row.text, priority = rowIdx)
                        if (fromMemo != null) {
                            fromMemo
                        } else {
                            val fromGlobal = SpatialMarkdownParser.peekChunkedCached(row.text)
                            when {
                                fromGlobal != null -> {
                                    val isLarge = row.text.length >= ASYNC_MARKDOWN_PARSE_THRESHOLD_CHARS
                                    if (finalizedMemo != null) {
                                        val limit = if (isLarge) finalizedMemo.warmBudgetBytes else finalizedMemo.maxBytes
                                        val admitted = finalizedMemo.put(
                                            stableId = row.stableId,
                                            text = row.text,
                                            chunks = fromGlobal,
                                            priority = rowIdx,
                                            budgetLimitBytes = limit,
                                        )
                                        // If a large global-cache entry fails memo admission (e.g. giant single-block
                                        // 800 KB paragraph), route it through bounded segment virtualization instead!
                                        if (!admitted && isLarge) null else fromGlobal
                                    } else {
                                        fromGlobal
                                    }
                                }
                                row.text.length >= ASYNC_MARKDOWN_PARSE_THRESHOLD_CHARS -> null
                                else -> {
                                    val parsed = SpatialMarkdownParser.parseAndChunkForDisplay(row.text, streaming = false)
                                    finalizedMemo?.put(row.stableId, row.text, parsed, priority = rowIdx)
                                    parsed
                                }
                            }
                        }
                    }
                    if (chunks == null) {
                        if (row.stableId in queuedWarmIds) {
                            out += TimelineListItem.MessageSlice(
                                row = row,
                                blocks = null,
                                chunkIndex = 0,
                                totalChunks = 1,
                                awaitingWarm = true,
                            )
                        } else {
                            // Preserve LazyColumn virtualization for non-admitted / oversized large messages
                            // by reusing bounded ~4 KB display segments parsed on demand while visible.
                            val segments = finalizedMemo?.getOrCreateFallbackSegments(row.stableId, row.text)
                                ?: SpatialMarkdownChunker.splitRawIntoDisplaySegments(row.text)
                            if (segments.size <= 1) {
                                out += TimelineListItem.MessageSlice(
                                    row = row,
                                    blocks = null,
                                    chunkIndex = 0,
                                    totalChunks = 1,
                                    awaitingWarm = false,
                                    segmentText = segments.firstOrNull(),
                                )
                            } else {
                                segments.forEachIndexed { idx, seg ->
                                    out += TimelineListItem.MessageSlice(
                                        row = row,
                                        blocks = null,
                                        chunkIndex = idx,
                                        totalChunks = segments.size,
                                        awaitingWarm = false,
                                        segmentText = seg,
                                    )
                                }
                            }
                        }
                    } else if (chunks.size <= 1) {
                        out += TimelineListItem.MessageSlice(
                            row = row,
                            blocks = chunks.firstOrNull(),
                            chunkIndex = 0,
                            totalChunks = 1,
                            awaitingWarm = false,
                        )
                    } else {
                        chunks.forEachIndexed { idx, slice ->
                            out += TimelineListItem.MessageSlice(row, blocks = slice, chunkIndex = idx, totalChunks = chunks.size)
                        }
                    }
                }
            }
        }
    }
    return TimelineFlattenResult(items = out, pendingLargeFinalized = pendingLarge.orEmpty())
}

@Composable
private fun ChatBubbleRow(
    sessionKey: SessionKey,
    row: TranscriptRow.MessageRow,
    blocks: List<SpatialMarkdownBlock>?,
    segmentText: String? = null,
    awaitingWarm: Boolean = false,
    isFirstChunk: Boolean,
    isLastChunk: Boolean,
    highlighted: Boolean = false,
    starSource: persona.core.contracts.api.StarredSource? = null,
    starredState: persona.spacepro.state.SpatialStarredMessagesState = persona.spacepro.state.SpatialStarredMessagesState(),
    onToggleStar: (() -> Unit)? = null,
    copied: Boolean = false,
    onCopyMessage: (() -> Unit)? = null,
    expandingFullItem: Boolean = false,
    expandFullItemError: String? = null,
    onExpandFullItem: (() -> Unit)? = null,
    onLoadChatImage: (suspend (SessionKey, String) -> ByteArray?)?,
    onOpenLightbox: (ImageBitmap) -> Unit,
    onAsyncLayoutExpanded: (() -> Unit)? = null,
) {
    val palette = LocalSpatialPalette.current
    val alignment = if (row.isUser) Alignment.End else Alignment.Start
    val surfaceColor = if (row.isUser) palette.userBubbleSurface else palette.assistantCardSurface
    val radius = SpatialTokens.CardRadius
    val bubbleShape = RoundedCornerShape(
        topStart = if (isFirstChunk) radius else 0.dp,
        topEnd = if (isFirstChunk) radius else 0.dp,
        bottomStart = if (isLastChunk) radius else 0.dp,
        bottomEnd = if (isLastChunk) radius else 0.dp,
    )

    Column(
        modifier = Modifier.fillMaxWidth(),
        horizontalAlignment = alignment,
    ) {
        Column(
            modifier = Modifier
                .widthIn(max = if (row.isUser) 660.dp else 760.dp)
                .clip(bubbleShape)
                .background(surfaceColor)
                .then(
                    if (highlighted) Modifier.border(2.dp, palette.accent, bubbleShape) else Modifier,
                )
                .padding(
                    start = 20.dp,
                    end = 20.dp,
                    top = if (isFirstChunk) 14.dp else 6.dp,
                    bottom = if (isLastChunk) 14.dp else 6.dp,
                ),
            verticalArrangement = Arrangement.spacedBy(8.dp),
        ) {
            if (row.text.isNotEmpty()) {
                if (row.isUser) {
                    Text(
                        text = row.text,
                        style = spatialBodyStyle(),
                        color = PicoTheme.colorScheme.labelPrimary,
                    )
                } else if (!blocks.isNullOrEmpty()) {
                    SpatialMarkdownBlocks(
                        blocks = blocks,
                        textColor = PicoTheme.colorScheme.labelPrimary,
                        onAsyncLayoutExpanded = onAsyncLayoutExpanded,
                    )
                } else if (awaitingWarm) {
                    Text(
                        text = formatWarmPlaceholderText(row.text),
                        style = spatialBodyStyle(),
                        color = PicoTheme.colorScheme.labelPrimary,
                    )
                } else {
                    SpatialMarkdownText(
                        markdown = segmentText ?: row.text,
                        textColor = PicoTheme.colorScheme.labelPrimary,
                        onAsyncLayoutExpanded = onAsyncLayoutExpanded,
                    )
                }
            }
            if (isLastChunk && row.imageItemIds.isNotEmpty()) {
                SpatialChatImageStrip(
                    sessionKey = sessionKey,
                    imageItemIds = row.imageItemIds,
                    inlinePayloads = row.inlineImagePayloads,
                    onLoadChatImage = onLoadChatImage,
                    onOpenLightbox = onOpenLightbox,
                    onAsyncLayoutExpanded = onAsyncLayoutExpanded,
                )
            } else if (isLastChunk && row.imageCount > 0) {
                Text(
                    text = pluralStringResource(R.plurals.spacepro_photo_count, row.imageCount, row.imageCount),
                    style = spatialMetaStyle(),
                    color = PicoTheme.colorScheme.labelSecondary,
                )
            }
            if (isLastChunk && SpatialTranscriptPagingModel.isRowTruncated(row) && onExpandFullItem != null) {
                SpatialTruncatedMessageAction(
                    fullSizeBytes = row.fullSize ?: 0,
                    expanding = expandingFullItem,
                    expandError = expandFullItemError,
                    onExpand = onExpandFullItem,
                )
            }
            if (isLastChunk) {
                val isStarred = starSource != null && starredState.isStarred(starSource)
                val showStarChip = starSource != null && onToggleStar != null &&
                    starredState.supported && (isStarred || starredState.canWrite)
                if (row.optimisticStatus != null || showStarChip || onCopyMessage != null) {
                    Row(
                        horizontalArrangement = Arrangement.spacedBy(SpatialTokens.GapCozy),
                        verticalAlignment = Alignment.CenterVertically,
                    ) {
                        row.optimisticStatus?.let { status ->
                            val statusRes = when (status) {
                                OptimisticStatus.Processing -> R.string.spacepro_processing
                                OptimisticStatus.Held -> R.string.spacepro_held
                                OptimisticStatus.Delivered -> R.string.spacepro_delivered
                                OptimisticStatus.Failed -> R.string.spacepro_failed_to_send
                            }
                            val statusColor = when (status) {
                                OptimisticStatus.Processing -> palette.workingText
                                OptimisticStatus.Held -> palette.needsYouText
                                OptimisticStatus.Delivered -> PicoTheme.colorScheme.labelTertiary
                                OptimisticStatus.Failed -> palette.dangerAccent
                            }
                            Text(
                                text = stringResource(statusRes),
                                style = spatialMetaStyle(),
                                color = statusColor,
                            )
                        }
                        if (onCopyMessage != null) {
                            val copyShape = RoundedCornerShape(SpatialTokens.PillRadius)
                            val copyBg = if (copied) palette.accent.copy(alpha = if (palette.isDark) 0.24f else 0.12f) else Color.Transparent
                            val copyBorder = if (copied) palette.accent.copy(alpha = 0.45f) else palette.subtleBorder
                            val copyInk = if (copied) palette.accent else PicoTheme.colorScheme.labelSecondary
                            Row(
                                modifier = Modifier
                                    .spatialCompactHitTarget()
                                    .clip(copyShape)
                                    .background(copyBg)
                                    .border(1.dp, copyBorder, copyShape)
                                    .spatialControlFocus(SpatialTokens.PillRadius)
                                    .then(if (palette.isDark) Modifier else Modifier.spatialHoverEffect())
                                    .clickable(role = Role.Button, onClick = onCopyMessage)
                                    .padding(horizontal = 10.dp, vertical = 6.dp),
                                verticalAlignment = Alignment.CenterVertically,
                                horizontalArrangement = Arrangement.Center,
                            ) {
                                Text(
                                    text = stringResource(if (copied) R.string.spacepro_chat_copied_badge else R.string.spacepro_chat_copy_cta),
                                    style = spatialMetaStyle(),
                                    color = copyInk,
                                    maxLines = 1,
                                    overflow = TextOverflow.Ellipsis,
                                )
                            }
                        }
                        if (starSource != null && onToggleStar != null && starredState.supported && (isStarred || starredState.canWrite)) {
                            SpatialMessageStarChip(
                                starred = isStarred,
                                pending = starredState.isPending(starSource),
                                canWrite = starredState.canWrite,
                                onToggle = onToggleStar,
                            )
                        }
                    }
                }
            }
        }
    }
}

@Composable
private fun SpatialChatImageStrip(
    sessionKey: SessionKey,
    imageItemIds: List<String>,
    inlinePayloads: Map<String, ImagePayload>,
    onLoadChatImage: (suspend (SessionKey, String) -> ByteArray?)?,
    onOpenLightbox: (ImageBitmap) -> Unit,
    onAsyncLayoutExpanded: (() -> Unit)? = null,
) {
    LazyRow(
        horizontalArrangement = Arrangement.spacedBy(10.dp),
    ) {
        items(imageItemIds, key = { it }) { itemId ->
            SpatialChatImageThumbnail(
                sessionKey = sessionKey,
                itemId = itemId,
                inlinePayload = inlinePayloads[itemId],
                onLoadChatImage = onLoadChatImage,
                onOpenLightbox = onOpenLightbox,
                onAsyncLayoutExpanded = onAsyncLayoutExpanded,
            )
        }
    }
}

@Composable
private fun SpatialChatImageThumbnail(
    sessionKey: SessionKey,
    itemId: String,
    inlinePayload: ImagePayload?,
    onLoadChatImage: (suspend (SessionKey, String) -> ByteArray?)?,
    onOpenLightbox: (ImageBitmap) -> Unit,
    onAsyncLayoutExpanded: (() -> Unit)? = null,
) {
    val palette = LocalSpatialPalette.current
    val previewDesc = stringResource(R.string.spacepro_image_preview_desc)
    var bitmap by remember(sessionKey, itemId) { mutableStateOf(SpatialImageCache.peek(sessionKey, itemId)) }
    var failed by remember(sessionKey, itemId) { mutableStateOf(false) }
    var retryNonce by remember(sessionKey, itemId) { mutableIntStateOf(0) }

    LaunchedEffect(sessionKey, itemId, inlinePayload, retryNonce) {
        if (bitmap != null) return@LaunchedEffect
        failed = false
        val cacheGeneration = SpatialImageCache.currentGeneration()
        val decoded = withContext(Dispatchers.IO) {
            SpatialImageCache.peek(sessionKey, itemId)
                ?: SpatialImageCache.decodeInlinePayload(
                    sessionKey = sessionKey,
                    itemId = itemId,
                    payload = inlinePayload,
                    expectedGeneration = cacheGeneration,
                )
                ?: onLoadChatImage?.invoke(sessionKey, itemId)?.let { bytes ->
                    SpatialImageCache.decodeAndCache(
                        sessionKey = sessionKey,
                        itemId = itemId,
                        bytes = bytes,
                        expectedGeneration = cacheGeneration,
                    )
                }
        }
        if (decoded != null) {
            bitmap = decoded
            onAsyncLayoutExpanded?.invoke()
        } else {
            failed = true
        }
    }

    val shape = RoundedCornerShape(SpatialTokens.ControlRadius)
    val loaded = bitmap
    if (loaded != null) {
        Box(
            modifier = Modifier
                .widthIn(min = 140.dp, max = 300.dp)
                .heightIn(min = 100.dp, max = 210.dp)
                .clip(shape)
                .border(1.dp, palette.subtleBorder, shape)
                .spatialControlFocus(SpatialTokens.ControlRadius)
                .spatialHoverEffect()
                .clickable(role = Role.Button) { onOpenLightbox(loaded) }
                .semantics { contentDescription = previewDesc },
        ) {
            Image(
                bitmap = loaded,
                contentDescription = previewDesc,
                contentScale = ContentScale.Crop,
                modifier = Modifier.fillMaxSize(),
            )
        }
    } else if (failed) {
        Row(
            modifier = Modifier
                .clip(shape)
                .background(palette.readingInset)
                .padding(horizontal = 14.dp, vertical = 10.dp),
            verticalAlignment = Alignment.CenterVertically,
            horizontalArrangement = Arrangement.spacedBy(10.dp),
        ) {
            Text(
                text = stringResource(R.string.spacepro_image_failed),
                style = spatialMetaStyle(),
                color = PicoTheme.colorScheme.labelSecondary,
            )
            if (onLoadChatImage != null) {
                val retry: () -> Unit = { retryNonce++ }
                Button(
                    onClick = retry,
                    size = ButtonDefaults.Regular,
                    modifier = Modifier.spatialCompactHitTarget(),
                    colors = ButtonDefaults.buttonColors(
                        containerColor = palette.controlFill,
                        contentColor = palette.primaryInk,
                    ),
                ) {
                    Text(stringResource(R.string.spacepro_retry), style = spatialMetaStyle(), maxLines = 1)
                }
            }
        }
    } else {
        Box(
            modifier = Modifier
                .widthIn(min = 160.dp)
                .heightIn(min = 96.dp)
                .clip(shape)
                .background(palette.readingInset)
                .padding(16.dp),
            contentAlignment = Alignment.Center,
        ) {
            Text(
                text = stringResource(R.string.spacepro_image_loading),
                style = spatialMetaStyle(),
                color = PicoTheme.colorScheme.labelSecondary,
            )
        }
    }
}

@Composable
private fun SpatialImageLightbox(
    bitmap: ImageBitmap,
    onDismiss: () -> Unit,
) {
    val palette = LocalSpatialPalette.current
    var zoom by remember(bitmap) { mutableFloatStateOf(SpatialLightboxPan.MIN_ZOOM) }
    var panX by remember(bitmap) { mutableFloatStateOf(0f) }
    var panY by remember(bitmap) { mutableFloatStateOf(0f) }
    var viewportSize by remember(bitmap) { mutableStateOf(IntSize.Zero) }
    LaunchedEffect(zoom, viewportSize) {
        val (nx, ny) = SpatialLightboxPan.clampOffset(
            offsetX = panX,
            offsetY = panY,
            zoom = zoom,
            viewportWidthPx = viewportSize.width.toFloat(),
            viewportHeightPx = viewportSize.height.toFloat(),
            imageWidthPx = bitmap.width.toFloat(),
            imageHeightPx = bitmap.height.toFloat(),
        )
        panX = nx
        panY = ny
    }
    val secondaryColors = ButtonDefaults.buttonColors(
        containerColor = palette.controlFill,
        contentColor = palette.primaryInk,
    )
    Column(
        modifier = Modifier
            .fillMaxSize()
            .padding(20.dp)
            .adaptiveGlassSurface(
                fill = palette.floatingGlass,
                rim = palette.rimLight,
                radius = SpatialTokens.CardRadius,
            )
            .padding(18.dp),
        verticalArrangement = Arrangement.spacedBy(SpatialTokens.GapCozy),
    ) {
        Row(
            modifier = Modifier.fillMaxWidth(),
            verticalAlignment = Alignment.CenterVertically,
            horizontalArrangement = Arrangement.spacedBy(SpatialTokens.GapCozy),
        ) {
            Text(
                text = "${(zoom * 100).toInt()}%",
                style = spatialMetaStyle(),
                color = PicoTheme.colorScheme.labelSecondary,
                modifier = Modifier.weight(1f),
            )
            Button(
                onClick = { zoom = (zoom - SpatialLightboxPan.ZOOM_STEP).coerceAtLeast(SpatialLightboxPan.MIN_ZOOM) },
                enabled = zoom > SpatialLightboxPan.MIN_ZOOM,
                size = ButtonDefaults.Regular,
                modifier = Modifier.spatialCompactHitTarget(),
                colors = secondaryColors,
            ) { Text(stringResource(R.string.spacepro_image_zoom_out), style = spatialMetaStyle(), maxLines = 1) }
            Button(
                onClick = { zoom = SpatialLightboxPan.MIN_ZOOM },
                enabled = zoom != SpatialLightboxPan.MIN_ZOOM,
                size = ButtonDefaults.Regular,
                modifier = Modifier.spatialCompactHitTarget(),
                colors = secondaryColors,
            ) { Text(stringResource(R.string.spacepro_image_zoom_reset), style = spatialMetaStyle(), maxLines = 1) }
            Button(
                onClick = { zoom = (zoom + SpatialLightboxPan.ZOOM_STEP).coerceAtMost(SpatialLightboxPan.MAX_ZOOM) },
                enabled = zoom < SpatialLightboxPan.MAX_ZOOM,
                size = ButtonDefaults.Regular,
                modifier = Modifier.spatialCompactHitTarget(),
                colors = secondaryColors,
            ) { Text(stringResource(R.string.spacepro_image_zoom_in), style = spatialMetaStyle(), maxLines = 1) }
            Button(
                onClick = onDismiss,
                size = ButtonDefaults.Regular,
                modifier = Modifier.spatialHitTarget(),
                colors = ButtonDefaults.buttonColors(containerColor = palette.accent, contentColor = Color.White),
            ) { Text(stringResource(R.string.spacepro_close), style = spatialBodyStyle(), maxLines = 1) }
        }
        Box(
            modifier = Modifier
                .weight(1f)
                .fillMaxWidth()
                .clip(RoundedCornerShape(SpatialTokens.ControlRadius))
                .background(palette.canvasSurface)
                .onSizeChanged { measured ->
                    viewportSize = measured
                    val (nx, ny) = SpatialLightboxPan.clampOffset(
                        offsetX = panX,
                        offsetY = panY,
                        zoom = zoom,
                        viewportWidthPx = measured.width.toFloat(),
                        viewportHeightPx = measured.height.toFloat(),
                        imageWidthPx = bitmap.width.toFloat(),
                        imageHeightPx = bitmap.height.toFloat(),
                    )
                    panX = nx
                    panY = ny
                }
                .pointerInput(zoom, viewportSize) {
                    if (zoom <= SpatialLightboxPan.MIN_ZOOM) return@pointerInput
                    detectDragGestures { change, dragAmount ->
                        change.consume()
                        val (nx, ny) = SpatialLightboxPan.clampOffset(
                            offsetX = panX + dragAmount.x,
                            offsetY = panY + dragAmount.y,
                            zoom = zoom,
                            viewportWidthPx = viewportSize.width.toFloat(),
                            viewportHeightPx = viewportSize.height.toFloat(),
                            imageWidthPx = bitmap.width.toFloat(),
                            imageHeightPx = bitmap.height.toFloat(),
                        )
                        panX = nx
                        panY = ny
                    }
                }
                .padding(12.dp),
            contentAlignment = Alignment.Center,
        ) {
            Image(
                bitmap = bitmap,
                contentDescription = stringResource(R.string.spacepro_image_preview_desc),
                contentScale = ContentScale.Fit,
                modifier = Modifier
                    .fillMaxSize()
                    .graphicsLayer(
                        scaleX = zoom,
                        scaleY = zoom,
                        translationX = panX,
                        translationY = panY,
                    ),
            )
        }
    }
}

/** One photo waiting in the composer: what it is doing in plain words, Remove, and Retry when that can help. */
@Composable
private fun PendingPhotoTile(
    photo: PendingPhoto,
    onRemove: () -> Unit,
    onRetry: () -> Unit,
) {
    val palette = LocalSpatialPalette.current
    val state = photo.state
    val (label, color) = when (state) {
        PhotoState.Capturing -> stringResource(R.string.spacepro_photo_capturing) to palette.workingText
        PhotoState.Staging, PhotoState.Uploading ->
            stringResource(R.string.spacepro_photo_uploading) to palette.workingText
        is PhotoState.Ready -> stringResource(R.string.spacepro_photo_ready) to palette.positiveText
        is PhotoState.Failed -> stringResource(photoFailureTextRes(state.reason)) to palette.dangerAccent
    }
    Row(
        modifier = Modifier
            .widthIn(max = SpatialTokens.PhotoTileMaxWidth)
            .readingSurface(fill = palette.readingInset)
            .padding(SpatialTokens.CardInset),
        verticalAlignment = Alignment.CenterVertically,
        horizontalArrangement = Arrangement.spacedBy(SpatialTokens.CardInset),
    ) {
        SpatialLeadingIcon(R.drawable.ic_spacepro_camera)
        Text(
            text = label,
            style = spatialMetaStyle(),
            color = color,
            maxLines = 3,
            modifier = Modifier.weight(1f, fill = false),
        )
        val secondaryColors = ButtonDefaults.buttonColors(
            containerColor = PicoTheme.colorScheme.fillSecondary,
            contentColor = PicoTheme.colorScheme.labelPrimary,
        )
        if (state is PhotoState.Failed && state.retryable) {
            Button(
                onClick = onRetry,
                size = ButtonDefaults.Regular,
                modifier = Modifier.spatialHitTarget(),
                colors = secondaryColors,
            ) {
                Text(text = stringResource(R.string.spacepro_retry), style = spatialMetaStyle(), maxLines = 1)
            }
        }
        Button(
            onClick = onRemove,
            size = ButtonDefaults.Regular,
            modifier = Modifier.spatialHitTarget(),
            colors = secondaryColors,
            leadingIcon = { SpatialLeadingIcon(R.drawable.ic_spacepro_close) },
        ) {
            Text(text = stringResource(R.string.spacepro_photo_remove), style = spatialMetaStyle(), maxLines = 1)
        }
    }
}

/** Super Rule 2: collapsed by default into one expandable summary line; manual inspection always available. */
@Composable
private fun CollapsedToolsRow(
    row: TranscriptRow.ToolGroupRow,
    expanded: Boolean,
    onToggle: () -> Unit,
) {
    val palette = LocalSpatialPalette.current
    Column(
        modifier = Modifier
            .fillMaxWidth()
            .defaultMinSize(minHeight = SpatialTokens.CompactHitMin)
            .clip(RoundedCornerShape(SpatialTokens.ControlRadius))
            .background(palette.readingInset)
            .spatialControlFocus()
            .then(if (palette.isDark) Modifier else Modifier.spatialHoverEffect())
            .clickable(onClick = onToggle)
            .padding(horizontal = 18.dp, vertical = 14.dp),
        verticalArrangement = Arrangement.spacedBy(10.dp),
    ) {
        val label = if (expanded) {
            stringResource(R.string.spacepro_tools_summary_expanded, row.steps.size)
        } else {
            stringResource(R.string.spacepro_tools_summary_collapsed, row.steps.size)
        }
        Text(
            text = label,
            style = spatialBodyStyle(),
            color = PicoTheme.colorScheme.labelSecondary,
        )
        val reduceMotion = LocalSpatialReduceMotion.current
        AnimatedVisibility(
            visible = expanded,
            enter = SpatialMotion.revealEnter(reduceMotion),
            exit = SpatialMotion.revealExit(reduceMotion),
        ) {
            Column(verticalArrangement = Arrangement.spacedBy(8.dp)) {
                row.steps.forEach { step ->
                    Column(verticalArrangement = Arrangement.spacedBy(4.dp)) {
                        Text(
                            text = step.name,
                            style = spatialMetaStyle(),
                            color = if (step.isError) palette.dangerAccent else PicoTheme.colorScheme.labelPrimary,
                        )
                        if (step.detail.isNotBlank()) {
                            Text(
                                text = step.detail,
                                style = spatialMetaStyle(),
                                color = PicoTheme.colorScheme.labelSecondary,
                            )
                        }
                    }
                }
            }
        }
    }
}
