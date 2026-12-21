package persona.spacepro.ui

import android.content.ClipData
import android.content.ClipDescription
import android.content.ClipboardManager
import android.content.Context
import android.os.Build
import android.os.PersistableBundle
import androidx.compose.foundation.background
import androidx.compose.foundation.border
import androidx.compose.foundation.clickable
import androidx.compose.foundation.horizontalScroll
import androidx.compose.foundation.layout.Arrangement
import androidx.compose.foundation.layout.Box
import androidx.compose.foundation.layout.Column
import androidx.compose.foundation.layout.ExperimentalLayoutApi
import androidx.compose.foundation.layout.FlowRow
import androidx.compose.foundation.layout.PaddingValues
import androidx.compose.foundation.layout.Row
import androidx.compose.foundation.layout.Spacer
import androidx.compose.foundation.layout.defaultMinSize
import androidx.compose.foundation.layout.fillMaxSize
import androidx.compose.foundation.layout.fillMaxWidth
import androidx.compose.foundation.layout.heightIn
import androidx.compose.foundation.layout.padding
import androidx.compose.foundation.layout.width
import androidx.compose.foundation.lazy.LazyColumn
import androidx.compose.foundation.lazy.LazyListState
import androidx.compose.foundation.lazy.itemsIndexed
import androidx.compose.foundation.rememberScrollState
import androidx.compose.foundation.shape.RoundedCornerShape
import androidx.compose.foundation.text.BasicTextField
import androidx.compose.foundation.text.KeyboardActions
import androidx.compose.foundation.text.KeyboardOptions
import androidx.compose.runtime.Composable
import androidx.compose.runtime.Immutable
import androidx.compose.runtime.LaunchedEffect
import androidx.compose.runtime.getValue
import androidx.compose.runtime.mutableIntStateOf
import androidx.compose.runtime.mutableStateOf
import androidx.compose.runtime.remember
import androidx.compose.runtime.setValue
import androidx.compose.ui.Alignment
import androidx.compose.ui.Modifier
import androidx.compose.ui.draw.clip
import androidx.compose.ui.graphics.Color
import androidx.compose.ui.graphics.SolidColor
import androidx.compose.ui.platform.LocalContext
import androidx.compose.ui.platform.LocalFocusManager
import androidx.compose.ui.platform.LocalSoftwareKeyboardController
import androidx.compose.ui.res.pluralStringResource
import androidx.compose.ui.res.stringResource
import androidx.compose.ui.semantics.Role
import androidx.compose.ui.semantics.contentDescription
import androidx.compose.ui.semantics.semantics
import androidx.compose.ui.text.font.FontWeight
import androidx.compose.ui.text.input.ImeAction
import androidx.compose.ui.text.style.TextOverflow
import androidx.compose.ui.unit.dp
import com.pico.spatial.ui.design.PicoTheme
import com.pico.spatial.ui.design.Text
import com.pico.spatial.ui.foundation.hover.spatialHoverEffect
import kotlinx.coroutines.delay
import persona.core.contracts.HeldAgentMessage
import persona.core.contracts.Item
import persona.core.contracts.Session
import persona.core.contracts.SessionKey
import persona.core.contracts.api.RewindRestore
import persona.core.domain.sort.canEditQueue
import persona.core.domain.sort.ownQueued
import persona.spacepro.R
import persona.spacepro.state.SessionItemsLoadState
import persona.spacepro.state.SpatialPendingEditedSend
import persona.spacepro.state.SpatialQuotedReply
import persona.spacepro.state.SpatialTranscriptActionsModel
import persona.spacepro.state.SpatialTranscriptMutationErrorKind
import persona.spacepro.state.SpatialTranscriptMutationNoticeKind
import persona.spacepro.state.SpatialTranscriptMutationState
import persona.spacepro.state.SpatialTranscriptMutationsModel
import persona.spacepro.state.TranscriptRow

@Immutable
data class TranscriptMutationActions(
    val onRemoveQueued: (SessionKey, Int) -> Unit,
    val onSendQueuedNow: (SessionKey) -> Unit,
    val onRetryUndelivered: (SessionKey, String) -> Unit,
    val onDeleteUndelivered: (SessionKey, String) -> Unit,
    val onStopBackgroundAndSendUndelivered: (SessionKey, String) -> Unit,
    val onForkAtItem: (SessionKey, String) -> Unit,
    val onRewindToMessage: (SessionKey, TranscriptRow.MessageRow, RewindRestore) -> Unit,
    val onEditMessageInPlace: (SessionKey, TranscriptRow.MessageRow, String) -> Unit,
    val onRetryPendingEditedSend: (SessionKey) -> Unit,
    val onDismissFeedback: (SessionKey) -> Unit,
    val onDismissPendingEditedSend: (SessionKey) -> Unit,
)

/**
 * Copies [text] to the system clipboard using a fixed localized [clipLabel] (never raw session titles)
 * and marks the clip sensitive on Android 13+ so OS clipboard previews do not expose transcript contents.
 */
internal fun copySensitiveToClipboard(
    context: Context,
    clipLabel: String,
    text: String,
): Boolean {
    if (text.isEmpty()) return false
    val clipboard = context.getSystemService(Context.CLIPBOARD_SERVICE) as? ClipboardManager ?: return false
    return runCatching {
        val clip = ClipData.newPlainText(clipLabel, text)
        if (Build.VERSION.SDK_INT >= Build.VERSION_CODES.TIRAMISU) {
            clip.description.extras = PersistableBundle().apply {
                putBoolean(ClipDescription.EXTRA_IS_SENSITIVE, true)
            }
        }
        clipboard.setPrimaryClip(clip)
    }.isSuccess
}

/**
 * Cloud Crystal Transcript Inspector body rendered inside [SpatialSessionFilesPane] (Waves 38–39).
 * Provides:
 * - In-session search with circular match stepping, `stableId`-anchored highlight, and partial-history loading
 * - Queued messages management (`Remove` own queued items, `Send now`)
 * - Undelivered / kept message recovery (`Retry`, `Stop background & send`, 2-step `Delete`)
 * - Per-message redacted `Copy`, `Quote`, assistant `Branch` (`fork`), user 2-step `Rewind`, and in-place `Edit`
 *   with a safe send-only recovery banner if Phase-2 delivery fails after rewind.
 */
@OptIn(ExperimentalLayoutApi::class)
@Composable
internal fun SpatialTranscriptInspectorBody(
    sessionKey: SessionKey,
    hubGeneration: Long,
    session: Session?,
    speakerLabel: String,
    canSend: Boolean,
    rawItems: List<Item>,
    committedRows: List<TranscriptRow>,
    itemsLoad: SessionItemsLoadState?,
    hasLocalSending: Boolean,
    hasLocalQueued: Boolean,
    mutationState: SpatialTranscriptMutationState?,
    onInsertQuoteToDraft: ((SessionKey, SpatialQuotedReply) -> Boolean)?,
    onLoadOlderTranscript: ((SessionKey) -> Unit)?,
    mutationActions: TranscriptMutationActions?,
    modifier: Modifier = Modifier,
) {
    val palette = LocalSpatialPalette.current
    val context = LocalContext.current
    val focusManager = LocalFocusManager.current
    val keyboardController = LocalSoftwareKeyboardController.current
    val dismissKeyboard: () -> Unit = {
        focusManager.clearFocus()
        keyboardController?.hide()
    }
    val userLabel = stringResource(R.string.spacepro_chat_you_label)
    val effectiveSpeaker = speakerLabel.ifBlank { stringResource(R.string.spacepro_app_name) }
    val copyClipLabel = stringResource(R.string.spacepro_chat_copy_clip_label)
    val truncatedNotice = stringResource(R.string.spacepro_chat_export_truncated_warning)

    val searchableSlices = remember(committedRows) {
        SpatialTranscriptActionsModel.searchableSlicesForRows(committedRows)
    }

    var searchQuery by remember(sessionKey, hubGeneration) { mutableStateOf("") }
    var lastQuery by remember(sessionKey, hubGeneration) { mutableStateOf("") }
    var activeMatchCursor by remember(sessionKey, hubGeneration) { mutableIntStateOf(-1) }
    var activeMatchStableId by remember(sessionKey, hubGeneration) { mutableStateOf<String?>(null) }
    var scrollNonce by remember(sessionKey, hubGeneration) { mutableIntStateOf(0) }
    var copiedRowId by remember(sessionKey, hubGeneration) { mutableStateOf<String?>(null) }
    var copiedBadgeNonce by remember(sessionKey, hubGeneration) { mutableIntStateOf(0) }
    var quotedRowId by remember(sessionKey, hubGeneration) { mutableStateOf<String?>(null) }
    var quotedBadgeNonce by remember(sessionKey, hubGeneration) { mutableIntStateOf(0) }
    var editingRowId by remember(sessionKey, hubGeneration) { mutableStateOf<String?>(null) }
    var editDraft by remember(sessionKey, hubGeneration) { mutableStateOf("") }
    var rewindingRowId by remember(sessionKey, hubGeneration) { mutableStateOf<String?>(null) }
    var rewindIncludeCode by remember(sessionKey, hubGeneration) { mutableStateOf(false) }
    var confirmDeleteUndeliveredId by remember(sessionKey, hubGeneration) { mutableStateOf<String?>(null) }

    LaunchedEffect(copiedRowId, copiedBadgeNonce) {
        if (copiedRowId != null) {
            delay(2_500L)
            copiedRowId = null
        }
    }
    LaunchedEffect(quotedRowId, quotedBadgeNonce) {
        if (quotedRowId != null) {
            delay(2_500L)
            quotedRowId = null
        }
    }
    LaunchedEffect(mutationState?.feedbackNonce) {
        if (mutationState?.feedbackKind == SpatialTranscriptMutationNoticeKind.EditedMessage) {
            editingRowId = null
            editDraft = ""
        }
        if (mutationState?.feedbackKind == SpatialTranscriptMutationNoticeKind.Rewound ||
            mutationState?.feedbackKind == SpatialTranscriptMutationNoticeKind.RewoundWithCode
        ) {
            rewindingRowId = null
            rewindIncludeCode = false
        }
        if (mutationState?.feedbackKind == SpatialTranscriptMutationNoticeKind.UndeliveredDeleted) {
            confirmDeleteUndeliveredId = null
        }
    }
    val pendingEdit = mutationState?.pendingEditedSend
    LaunchedEffect(pendingEdit != null) {
        if (pendingEdit != null) {
            editingRowId = null
            editDraft = ""
        }
    }
    val eligibilityByRowId = remember(session, rawItems, committedRows, hasLocalSending, hasLocalQueued, mutationActions != null) {
        if (mutationActions == null || session == null) {
            emptyMap()
        } else {
            buildMap(committedRows.size) {
                for (row in committedRows) {
                    if (row is TranscriptRow.MessageRow && row.isUser) {
                        SpatialTranscriptMutationsModel.evaluateRowRewindEdit(
                            session = session,
                            rawItems = rawItems,
                            row = row,
                            localSending = hasLocalSending,
                            localQueued = hasLocalQueued,
                        )?.let { put(row.stableId, it) }
                    }
                }
            }
        }
    }

    val matches = remember(searchableSlices, searchQuery) {
        SpatialTranscriptActionsModel.findTranscriptMatches(searchableSlices, searchQuery)
    }
    val activeMatchIndex = SpatialTranscriptActionsModel.clampMatchIndex(activeMatchCursor, matches.size)
    val activeMatch = matches.getOrNull(activeMatchIndex)

    LaunchedEffect(searchQuery, matches) {
        if (searchQuery != lastQuery) {
            lastQuery = searchQuery
            if (matches.isNotEmpty()) {
                activeMatchCursor = 0
                activeMatchStableId = matches[0].stableId
                scrollNonce++
            } else {
                activeMatchCursor = -1
                activeMatchStableId = null
            }
        } else if (matches.isEmpty()) {
            activeMatchCursor = -1
            activeMatchStableId = null
        } else {
            val anchored = activeMatchStableId?.let { id -> matches.indexOfFirst { it.stableId == id } } ?: -1
            val resolved = if (anchored >= 0) anchored else SpatialTranscriptActionsModel.clampMatchIndex(activeMatchCursor, matches.size)
            activeMatchCursor = resolved
            activeMatchStableId = matches.getOrNull(resolved)?.stableId
        }
    }

    val queuedItems = session?.queued.orEmpty()
    val undeliveredItems = session?.undelivered.orEmpty()
    val hasPartialHistory = itemsLoad?.hasOlder == true
    val headerItemsCount = (if (hasPartialHistory) 1 else 0) +
        (if (queuedItems.isNotEmpty()) 1 else 0) +
        (if (undeliveredItems.isNotEmpty()) 1 else 0)

    val listState = remember(sessionKey, hubGeneration) { LazyListState() }
    LaunchedEffect(scrollNonce) {
        if (scrollNonce <= 0) return@LaunchedEffect
        val match = activeMatch ?: return@LaunchedEffect
        if (match.rowIndex in committedRows.indices) {
            listState.animateScrollToItem(headerItemsCount + match.rowIndex)
        }
    }

    val mutationBusy = mutationState?.busy == true

    Column(
        modifier = modifier.fillMaxSize(),
        verticalArrangement = Arrangement.spacedBy(SpatialTokens.GapCozy),
    ) {
        // Search bar row
        Row(
            modifier = Modifier
                .fillMaxWidth()
                .adaptiveGlassSurface(
                    fill = palette.cardSurface,
                    rim = palette.subtleBorder,
                    radius = SpatialTokens.ControlRadius,
                )
                .padding(horizontal = 10.dp, vertical = 6.dp),
            verticalAlignment = Alignment.CenterVertically,
            horizontalArrangement = Arrangement.spacedBy(8.dp),
        ) {
            val placeholder = stringResource(R.string.spacepro_chat_search_placeholder)
            val inputShape = RoundedCornerShape(SpatialTokens.ControlRadius)
            Box(
                modifier = Modifier
                    .weight(1f)
                    .defaultMinSize(minHeight = SpatialTokens.CompactHitMin)
                    .clip(inputShape)
                    .background(palette.readingInset)
                    .border(1.dp, palette.subtleBorder, inputShape)
                    .spatialControlFocus(SpatialTokens.ControlRadius)
                    .padding(horizontal = 14.dp, vertical = 8.dp),
                contentAlignment = Alignment.CenterStart,
            ) {
                BasicTextField(
                    value = searchQuery,
                    onValueChange = { searchQuery = it },
                    singleLine = true,
                    textStyle = spatialBodyStyle().copy(color = palette.primaryInk),
                    cursorBrush = SolidColor(palette.accent),
                    keyboardOptions = KeyboardOptions(imeAction = ImeAction.Search),
                    keyboardActions = KeyboardActions(onSearch = { dismissKeyboard() }),
                    modifier = Modifier
                        .fillMaxWidth()
                        .semantics { contentDescription = placeholder },
                    decorationBox = { innerField ->
                        if (searchQuery.isEmpty()) {
                            Text(
                                text = placeholder,
                                style = spatialBodyStyle(),
                                color = palette.secondaryInk,
                                maxLines = 1,
                                overflow = TextOverflow.Ellipsis,
                            )
                        }
                        innerField()
                    },
                )
            }
            Row(
                modifier = Modifier.horizontalScroll(rememberScrollState()),
                verticalAlignment = Alignment.CenterVertically,
                horizontalArrangement = Arrangement.spacedBy(8.dp),
            ) {
                if (searchQuery.trim().isNotEmpty()) {
                    val countText = if (matches.isNotEmpty() && activeMatchIndex >= 0) {
                        stringResource(R.string.spacepro_chat_search_count, activeMatchIndex + 1, matches.size)
                    } else {
                        stringResource(R.string.spacepro_chat_search_no_matches)
                    }
                    Text(
                        text = countText,
                        style = spatialMetaStyle(),
                        color = if (matches.isNotEmpty()) palette.primaryInk else palette.secondaryInk,
                        maxLines = 1,
                    )
                }
                SpatialTranscriptActionChip(
                    label = stringResource(R.string.spacepro_chat_search_prev),
                    enabled = matches.size > 1,
                    onClick = {
                        dismissKeyboard()
                        val next = SpatialTranscriptActionsModel.prevMatchIndex(activeMatchIndex, matches.size)
                        if (next >= 0) {
                            activeMatchCursor = next
                            activeMatchStableId = matches.getOrNull(next)?.stableId
                            scrollNonce++
                        }
                    },
                )
                SpatialTranscriptActionChip(
                    label = stringResource(R.string.spacepro_chat_search_next),
                    enabled = matches.size > 1,
                    onClick = {
                        dismissKeyboard()
                        val next = SpatialTranscriptActionsModel.nextMatchIndex(activeMatchIndex, matches.size)
                        if (next >= 0) {
                            activeMatchCursor = next
                            activeMatchStableId = matches.getOrNull(next)?.stableId
                            scrollNonce++
                        }
                    },
                )
                if (searchQuery.isNotEmpty()) {
                    SpatialTranscriptActionChip(
                        label = stringResource(R.string.spacepro_close),
                        onClick = {
                            dismissKeyboard()
                            searchQuery = ""
                            activeMatchCursor = -1
                            activeMatchStableId = null
                        },
                    )
                }
            }
        }

        // Phase-2 send-only recovery banner if an in-place edit rewound cleanly but sending failed
        if (pendingEdit != null && mutationActions != null) {
            SpatialPendingEditedSendBanner(
                pending = pendingEdit,
                busy = mutationBusy,
                onRetrySend = { mutationActions.onRetryPendingEditedSend(sessionKey) },
                onCopyDraft = {
                    copySensitiveToClipboard(
                        context = context,
                        clipLabel = copyClipLabel,
                        text = SpatialTranscriptActionsModel.redactForClipboard(pendingEdit.text),
                    )
                },
                onDismiss = { mutationActions.onDismissPendingEditedSend(sessionKey) },
            )
        } else if (mutationState?.hasFeedback == true && mutationActions != null) {
            SpatialTranscriptMutationFeedbackBanner(
                mutationState = mutationState,
                onDismiss = { mutationActions.onDismissFeedback(sessionKey) },
            )
        }

        if (committedRows.isEmpty() && queuedItems.isEmpty() && undeliveredItems.isEmpty() && !hasPartialHistory) {
            Box(
                modifier = Modifier
                    .weight(1f)
                    .fillMaxWidth(),
                contentAlignment = Alignment.Center,
            ) {
                Text(
                    text = stringResource(R.string.spacepro_no_messages),
                    style = spatialBodyStyle(),
                    color = palette.secondaryInk,
                )
            }
        } else {
            LazyColumn(
                state = listState,
                modifier = Modifier
                    .weight(1f)
                    .fillMaxWidth(),
                contentPadding = PaddingValues(bottom = 96.dp),
                verticalArrangement = Arrangement.spacedBy(SpatialTokens.GapCozy),
            ) {
                if (hasPartialHistory) {
                    item(key = "transcript-partial-history") {
                        SpatialPartialHistoryInspectorBanner(
                            loadingOlder = itemsLoad.loadingOlder,
                            onLoadOlder = onLoadOlderTranscript?.let { cb -> { cb(sessionKey) } },
                        )
                    }
                }
                if (queuedItems.isNotEmpty() && session != null) {
                    item(key = "transcript-queued-card") {
                        SpatialQueuedMessagesCard(
                            session = session,
                            queuedItems = queuedItems,
                            busy = mutationBusy,
                            onRemoveAt = mutationActions?.let { actions -> { idx -> actions.onRemoveQueued(sessionKey, idx) } },
                            onSendNow = mutationActions?.let { actions -> { actions.onSendQueuedNow(sessionKey) } },
                        )
                    }
                }
                if (undeliveredItems.isNotEmpty()) {
                    item(key = "transcript-undelivered-card") {
                        SpatialUndeliveredMessagesCard(
                            items = undeliveredItems,
                            busy = mutationBusy,
                            confirmDeleteId = confirmDeleteUndeliveredId,
                            onRequestDelete = { id -> confirmDeleteUndeliveredId = id },
                            onCancelDelete = { confirmDeleteUndeliveredId = null },
                            onConfirmDelete = mutationActions?.let { actions -> { id -> actions.onDeleteUndelivered(sessionKey, id) } },
                            onRetry = mutationActions?.let { actions -> { id -> actions.onRetryUndelivered(sessionKey, id) } },
                            onStopBackgroundAndSend = mutationActions?.let { actions ->
                                { id -> actions.onStopBackgroundAndSendUndelivered(sessionKey, id) }
                            },
                        )
                    }
                }
                itemsIndexed(committedRows, key = { _, row -> row.stableId }) { idx, row ->
                    val isMatched = activeMatch?.rowIndex == idx && activeMatch.stableId == row.stableId
                    val cardShape = RoundedCornerShape(SpatialTokens.CardRadius)
                    val cardFill = when {
                        row is TranscriptRow.MessageRow && row.isUser -> palette.userBubbleSurface
                        else -> palette.cardSurface
                    }
                    Column(
                        modifier = Modifier
                            .fillMaxWidth()
                            .clip(cardShape)
                            .background(cardFill)
                            .border(
                                width = if (isMatched) 2.dp else 1.dp,
                                color = if (isMatched) palette.accent else palette.subtleBorder,
                                shape = cardShape,
                            )
                            .padding(horizontal = 16.dp, vertical = 12.dp),
                        verticalArrangement = Arrangement.spacedBy(8.dp),
                    ) {
                        when (row) {
                            is TranscriptRow.MessageRow -> {
                                val author = if (row.isUser) {
                                    userLabel
                                } else {
                                    row.senderName?.trim()?.takeIf(String::isNotEmpty) ?: effectiveSpeaker
                                }
                                Row(
                                    modifier = Modifier.fillMaxWidth(),
                                    horizontalArrangement = Arrangement.SpaceBetween,
                                    verticalAlignment = Alignment.CenterVertically,
                                ) {
                                    Text(
                                        text = SpatialTranscriptActionsModel.redactForClipboard(author),
                                        style = spatialMetaStyle().copy(fontWeight = FontWeight.SemiBold),
                                        color = if (row.isUser) palette.accent else palette.primaryInk,
                                        maxLines = 1,
                                        overflow = TextOverflow.Ellipsis,
                                    )
                                    SpatialTranscriptActionsModel.formatDisplayTimestamp(row.timestamp)?.let { ts ->
                                        Text(
                                            text = ts,
                                            style = spatialMetaStyle(),
                                            color = palette.secondaryInk,
                                            maxLines = 1,
                                        )
                                    }
                                }
                                val displayBody = remember(row.stableId, row.text, row.fullSize, truncatedNotice) {
                                    SpatialTranscriptActionsModel.prepareCopyText(row, truncatedNotice = truncatedNotice)
                                }
                                if (displayBody.isNotEmpty()) {
                                    Text(
                                        text = displayBody,
                                        style = spatialBodyStyle(),
                                        color = palette.primaryInk,
                                        maxLines = 8,
                                        overflow = TextOverflow.Ellipsis,
                                    )
                                }
                                val imgCount = maxOf(row.imageCount, row.imageItemIds.size)
                                if (imgCount > 0) {
                                    Text(
                                        text = pluralStringResource(R.plurals.spacepro_photo_count, imgCount, imgCount),
                                        style = spatialMetaStyle(),
                                        color = palette.secondaryInk,
                                    )
                                }

                                val canFork = mutationActions != null && SpatialTranscriptMutationsModel.canForkRow(session, row)
                                val eligibility = eligibilityByRowId[row.stableId]
                                val canEditHere = eligibility?.canEditInPlace == true && mutationActions != null && pendingEdit == null
                                val canRewindHere = eligibility?.canRewind == true && mutationActions != null
                                val canRewindCodeHere = eligibility?.canRewindCode == true

                                if (displayBody.isNotEmpty() || canFork || canEditHere || canRewindHere) {
                                    FlowRow(
                                        horizontalArrangement = Arrangement.spacedBy(SpatialTokens.GapCozy),
                                        verticalArrangement = Arrangement.spacedBy(6.dp),
                                    ) {
                                        if (displayBody.isNotEmpty()) {
                                            val isCopied = copiedRowId == row.stableId
                                            SpatialTranscriptActionChip(
                                                label = stringResource(
                                                    if (isCopied) R.string.spacepro_chat_copied_badge else R.string.spacepro_chat_copy_cta,
                                                ),
                                                highlighted = isCopied,
                                                onClick = {
                                                    if (copySensitiveToClipboard(context, copyClipLabel, displayBody)) {
                                                        copiedRowId = row.stableId
                                                        copiedBadgeNonce++
                                                    }
                                                },
                                            )
                                            if (canSend && onInsertQuoteToDraft != null) {
                                                val isQuoted = quotedRowId == row.stableId
                                                SpatialTranscriptActionChip(
                                                    label = stringResource(
                                                        if (isQuoted) R.string.spacepro_chat_quoted_badge else R.string.spacepro_chat_quote_cta,
                                                    ),
                                                    highlighted = isQuoted,
                                                    onClick = {
                                                        val quote = SpatialTranscriptActionsModel.buildQuotedReply(
                                                            row = row,
                                                            speakerLabel = effectiveSpeaker,
                                                            userLabel = userLabel,
                                                        )
                                                        if (quote != null && onInsertQuoteToDraft(sessionKey, quote)) {
                                                            quotedRowId = row.stableId
                                                            quotedBadgeNonce++
                                                        }
                                                    },
                                                )
                                            }
                                        }
                                        if (canFork) {
                                            val itemId = row.itemId
                                            if (itemId != null) {
                                                SpatialTranscriptActionChip(
                                                    label = stringResource(R.string.spacepro_transcript_branch_cta),
                                                    enabled = !mutationBusy,
                                                    onClick = {
                                                        dismissKeyboard()
                                                        mutationActions.onForkAtItem(sessionKey, itemId)
                                                    },
                                                )
                                            }
                                        }
                                        if (canEditHere) {
                                            val isEditing = editingRowId == row.stableId
                                            SpatialTranscriptActionChip(
                                                label = stringResource(R.string.spacepro_transcript_edit_cta),
                                                highlighted = isEditing,
                                                enabled = !mutationBusy,
                                                onClick = {
                                                    if (isEditing) {
                                                        editingRowId = null
                                                        editDraft = ""
                                                    } else {
                                                        rewindingRowId = null
                                                        editingRowId = row.stableId
                                                        editDraft = row.text
                                                    }
                                                },
                                            )
                                        }
                                        if (canRewindHere) {
                                            val isRewinding = rewindingRowId == row.stableId
                                            SpatialTranscriptActionChip(
                                                label = stringResource(R.string.spacepro_transcript_rewind_cta),
                                                highlighted = isRewinding,
                                                enabled = !mutationBusy,
                                                onClick = {
                                                    if (isRewinding) {
                                                        rewindingRowId = null
                                                        rewindIncludeCode = false
                                                    } else {
                                                        editingRowId = null
                                                        rewindingRowId = row.stableId
                                                        rewindIncludeCode = false
                                                    }
                                                },
                                            )
                                        }
                                    }
                                }

                                // Inline in-place message edit composer (zero autoFocus)
                                if (editingRowId == row.stableId && canEditHere) {
                                    val editShape = RoundedCornerShape(SpatialTokens.ControlRadius)
                                    val editPlaceholder = stringResource(R.string.spacepro_transcript_edit_placeholder)
                                    Column(
                                        modifier = Modifier
                                            .fillMaxWidth()
                                            .clip(editShape)
                                            .background(palette.readingInset)
                                            .border(1.dp, palette.subtleBorder, editShape)
                                            .padding(12.dp),
                                        verticalArrangement = Arrangement.spacedBy(8.dp),
                                    ) {
                                        Box(
                                            modifier = Modifier
                                                .fillMaxWidth()
                                                .heightIn(min = SpatialTokens.CompactHitMin)
                                                .clip(editShape)
                                                .background(palette.cardSurface)
                                                .border(1.dp, palette.subtleBorder, editShape)
                                                .spatialControlFocus(SpatialTokens.ControlRadius)
                                                .padding(horizontal = 12.dp, vertical = 8.dp),
                                        ) {
                                            BasicTextField(
                                                value = editDraft,
                                                onValueChange = { editDraft = it },
                                                textStyle = spatialBodyStyle().copy(color = palette.primaryInk),
                                                cursorBrush = SolidColor(palette.accent),
                                                maxLines = 5,
                                                modifier = Modifier
                                                    .fillMaxWidth()
                                                    .semantics { contentDescription = editPlaceholder },
                                                decorationBox = { inner ->
                                                    if (editDraft.isEmpty()) {
                                                        Text(
                                                            text = editPlaceholder,
                                                            style = spatialBodyStyle(),
                                                            color = palette.secondaryInk,
                                                        )
                                                    }
                                                    inner()
                                                },
                                            )
                                        }
                                        Row(
                                            horizontalArrangement = Arrangement.spacedBy(SpatialTokens.GapCozy),
                                            verticalAlignment = Alignment.CenterVertically,
                                        ) {
                                            SpatialGitPillButton(
                                                label = stringResource(R.string.spacepro_transcript_edit_save),
                                                tone = SpatialGitButtonTone.Primary,
                                                enabled = !mutationBusy && editDraft.trim().isNotEmpty() && editDraft.trim() != row.text.trim(),
                                                onClick = {
                                                    dismissKeyboard()
                                                    mutationActions.onEditMessageInPlace(sessionKey, row, editDraft)
                                                },
                                            )
                                            SpatialTranscriptActionChip(
                                                label = stringResource(R.string.spacepro_cancel),
                                                enabled = !mutationBusy,
                                                onClick = {
                                                    dismissKeyboard()
                                                    editingRowId = null
                                                    editDraft = ""
                                                },
                                            )
                                        }
                                    }
                                }

                                // Explicit 2-step rewind confirmation panel with DestructiveGap
                                if (rewindingRowId == row.stableId && canRewindHere) {
                                    val confirmShape = RoundedCornerShape(SpatialTokens.ControlRadius)
                                    Column(
                                        modifier = Modifier
                                            .fillMaxWidth()
                                            .clip(confirmShape)
                                            .background(palette.readingInset)
                                            .border(1.dp, palette.dangerAccent.copy(alpha = 0.45f), confirmShape)
                                            .padding(12.dp),
                                        verticalArrangement = Arrangement.spacedBy(8.dp),
                                    ) {
                                        Text(
                                            text = stringResource(R.string.spacepro_transcript_rewind_confirm_desc),
                                            style = spatialMetaStyle(),
                                            color = palette.primaryInk,
                                        )
                                        if (canRewindCodeHere) {
                                            FlowRow(
                                                horizontalArrangement = Arrangement.spacedBy(SpatialTokens.GapCozy),
                                                verticalArrangement = Arrangement.spacedBy(6.dp),
                                            ) {
                                                SpatialTranscriptActionChip(
                                                    label = stringResource(R.string.spacepro_transcript_rewind_conv_only),
                                                    highlighted = !rewindIncludeCode,
                                                    enabled = !mutationBusy,
                                                    onClick = { rewindIncludeCode = false },
                                                )
                                                SpatialTranscriptActionChip(
                                                    label = stringResource(R.string.spacepro_transcript_rewind_code_and_conv),
                                                    highlighted = rewindIncludeCode,
                                                    enabled = !mutationBusy,
                                                    onClick = { rewindIncludeCode = true },
                                                )
                                            }
                                        }
                                        Row(
                                            verticalAlignment = Alignment.CenterVertically,
                                        ) {
                                            SpatialTranscriptActionChip(
                                                label = stringResource(R.string.spacepro_cancel),
                                                enabled = !mutationBusy,
                                                onClick = {
                                                    rewindingRowId = null
                                                    rewindIncludeCode = false
                                                },
                                            )
                                            Spacer(Modifier.width(SpatialTokens.DestructiveGap))
                                            SpatialGitPillButton(
                                                label = stringResource(R.string.spacepro_transcript_rewind_confirm_cta),
                                                tone = SpatialGitButtonTone.DangerSolid,
                                                enabled = !mutationBusy,
                                                onClick = {
                                                    val restore = if (canRewindCodeHere && rewindIncludeCode) {
                                                        RewindRestore.CodeAndConversation
                                                    } else {
                                                        RewindRestore.Conversation
                                                    }
                                                    mutationActions.onRewindToMessage(sessionKey, row, restore)
                                                },
                                            )
                                        }
                                    }
                                }
                            }
                            is TranscriptRow.ToolGroupRow -> {
                                Text(
                                    text = stringResource(R.string.spacepro_chat_export_tools_summary, row.steps.size),
                                    style = spatialMetaStyle().copy(fontWeight = FontWeight.SemiBold),
                                    color = palette.secondaryInk,
                                    maxLines = 1,
                                    overflow = TextOverflow.Ellipsis,
                                )
                                val previewSteps = remember(row.stableId, row.steps) {
                                    row.steps.take(4).mapNotNull { step ->
                                        val name = SpatialTranscriptActionsModel.redactForClipboard(step.name).trim()
                                        val detail = SpatialTranscriptActionsModel.redactForClipboard(step.detail).trim()
                                        when {
                                            name.isNotEmpty() && detail.isNotEmpty() -> "$name · $detail"
                                            name.isNotEmpty() -> name
                                            detail.isNotEmpty() -> detail
                                            else -> null
                                        }
                                    }
                                }
                                previewSteps.forEach { line ->
                                    Text(
                                        text = line,
                                        style = spatialMetaStyle(),
                                        color = palette.primaryInk,
                                        maxLines = 2,
                                        overflow = TextOverflow.Ellipsis,
                                    )
                                }
                            }
                        }
                    }
                }
            }
        }
    }
}

@Composable
private fun SpatialPartialHistoryInspectorBanner(
    loadingOlder: Boolean,
    onLoadOlder: (() -> Unit)?,
) {
    val palette = LocalSpatialPalette.current
    val shape = RoundedCornerShape(SpatialTokens.ControlRadius)
    Row(
        modifier = Modifier
            .fillMaxWidth()
            .clip(shape)
            .background(palette.readingInset)
            .border(1.dp, palette.subtleBorder, shape)
            .padding(horizontal = 14.dp, vertical = 10.dp),
        verticalAlignment = Alignment.CenterVertically,
        horizontalArrangement = Arrangement.spacedBy(SpatialTokens.GapCozy),
    ) {
        Text(
            text = stringResource(R.string.spacepro_transcript_partial_history_notice),
            style = spatialMetaStyle(),
            color = palette.secondaryInk,
            modifier = Modifier.weight(1f),
        )
        if (onLoadOlder != null) {
            SpatialTranscriptActionChip(
                label = stringResource(
                    if (loadingOlder) R.string.spacepro_transcript_loading_older else R.string.spacepro_transcript_load_older,
                ),
                enabled = !loadingOlder,
                onClick = onLoadOlder,
            )
        }
    }
}

@OptIn(ExperimentalLayoutApi::class)
@Composable
private fun SpatialQueuedMessagesCard(
    session: Session,
    queuedItems: List<String>,
    busy: Boolean,
    onRemoveAt: ((Int) -> Unit)?,
    onSendNow: (() -> Unit)?,
) {
    val palette = LocalSpatialPalette.current
    val shape = RoundedCornerShape(SpatialTokens.CardRadius)
    val ownCount = session.ownQueued
    val canEdit = session.canEditQueue
    val canSteer = SpatialTranscriptMutationsModel.canSendQueuedNow(session)

    Column(
        modifier = Modifier
            .fillMaxWidth()
            .clip(shape)
            .background(palette.cardSurface)
            .border(1.dp, palette.accent.copy(alpha = 0.35f), shape)
            .padding(horizontal = 16.dp, vertical = 10.dp),
        verticalArrangement = Arrangement.spacedBy(6.dp),
    ) {
        Row(
            modifier = Modifier.fillMaxWidth(),
            verticalAlignment = Alignment.CenterVertically,
            horizontalArrangement = Arrangement.spacedBy(SpatialTokens.GapCozy),
        ) {
            Text(
                text = stringResource(R.string.spacepro_transcript_queued_title, queuedItems.size),
                style = spatialMetaStyle().copy(fontWeight = FontWeight.SemiBold),
                color = palette.accent,
                modifier = Modifier.weight(1f),
            )
            if (canSteer && onSendNow != null) {
                SpatialGitPillButton(
                    label = stringResource(R.string.spacepro_transcript_send_now_cta),
                    tone = SpatialGitButtonTone.Primary,
                    enabled = !busy,
                    onClick = onSendNow,
                )
            }
        }
        queuedItems.forEachIndexed { index, rawText ->
            val isOwn = index < ownCount
            val itemShape = RoundedCornerShape(SpatialTokens.ControlRadius)
            Row(
                modifier = Modifier
                    .fillMaxWidth()
                    .clip(itemShape)
                    .background(palette.readingInset)
                    .border(1.dp, palette.subtleBorder, itemShape)
                    .padding(horizontal = 12.dp, vertical = 6.dp),
                verticalAlignment = Alignment.CenterVertically,
                horizontalArrangement = Arrangement.spacedBy(SpatialTokens.GapCozy),
            ) {
                Column(
                    modifier = Modifier.weight(1f),
                    verticalArrangement = Arrangement.spacedBy(2.dp),
                ) {
                    Text(
                        text = SpatialTranscriptActionsModel.redactForClipboard(rawText),
                        style = spatialBodyStyle(),
                        color = palette.primaryInk,
                        maxLines = 3,
                        overflow = TextOverflow.Ellipsis,
                    )
                    if (!isOwn) {
                        Text(
                            text = stringResource(R.string.spacepro_transcript_queued_relayed_badge),
                            style = spatialMetaStyle(),
                            color = palette.secondaryInk,
                        )
                    }
                }
                if (isOwn && canEdit && onRemoveAt != null) {
                    SpatialTranscriptActionChip(
                        label = stringResource(R.string.spacepro_transcript_queue_remove_cta),
                        enabled = !busy,
                        onClick = { onRemoveAt(index) },
                    )
                }
            }
        }
    }
}

@OptIn(ExperimentalLayoutApi::class)
@Composable
private fun SpatialUndeliveredMessagesCard(
    items: List<HeldAgentMessage>,
    busy: Boolean,
    confirmDeleteId: String?,
    onRequestDelete: (String) -> Unit,
    onCancelDelete: () -> Unit,
    onConfirmDelete: ((String) -> Unit)?,
    onRetry: ((String) -> Unit)?,
    onStopBackgroundAndSend: ((String) -> Unit)?,
) {
    val palette = LocalSpatialPalette.current
    val shape = RoundedCornerShape(SpatialTokens.CardRadius)
    Column(
        modifier = Modifier
            .fillMaxWidth()
            .clip(shape)
            .background(palette.cardSurface)
            .border(1.dp, palette.dangerAccent.copy(alpha = 0.40f), shape)
            .padding(horizontal = 16.dp, vertical = 10.dp),
        verticalArrangement = Arrangement.spacedBy(6.dp),
    ) {
        Text(
            text = stringResource(R.string.spacepro_transcript_undelivered_title, items.size),
            style = spatialMetaStyle().copy(fontWeight = FontWeight.SemiBold),
            color = palette.dangerAccent,
        )
        items.forEach { entry ->
            val itemShape = RoundedCornerShape(SpatialTokens.ControlRadius)
            val statusLabel = when {
                entry.gaveUp -> stringResource(R.string.spacepro_transcript_undelivered_failed)
                entry.isBackgroundBlocked -> stringResource(R.string.spacepro_transcript_undelivered_bg_blocked)
                entry.isQueued -> stringResource(R.string.spacepro_transcript_undelivered_queued)
                else -> stringResource(R.string.spacepro_transcript_undelivered_waiting)
            }
            Column(
                modifier = Modifier
                    .fillMaxWidth()
                    .clip(itemShape)
                    .background(palette.readingInset)
                    .border(1.dp, palette.subtleBorder, itemShape)
                    .padding(horizontal = 12.dp, vertical = 8.dp),
                verticalArrangement = Arrangement.spacedBy(5.dp),
            ) {
                Row(
                    modifier = Modifier.fillMaxWidth(),
                    horizontalArrangement = Arrangement.SpaceBetween,
                    verticalAlignment = Alignment.CenterVertically,
                ) {
                    Text(
                        text = statusLabel,
                        style = spatialMetaStyle().copy(fontWeight = FontWeight.SemiBold),
                        color = if (entry.gaveUp) palette.dangerAccent else palette.accent,
                    )
                    SpatialTranscriptActionsModel.formatDisplayTimestamp(entry.at)?.let { ts ->
                        Text(text = ts, style = spatialMetaStyle(), color = palette.secondaryInk)
                    }
                }
                if (entry.text.isNotBlank()) {
                    Text(
                        text = SpatialTranscriptActionsModel.redactForClipboard(entry.text),
                        style = spatialBodyStyle(),
                        color = palette.primaryInk,
                        maxLines = 4,
                        overflow = TextOverflow.Ellipsis,
                    )
                }
                entry.error?.trim()?.takeIf(String::isNotEmpty)?.let { err ->
                    Text(
                        text = SpatialTranscriptActionsModel.redactForClipboard(err),
                        style = spatialMetaStyle(),
                        color = palette.dangerAccent,
                        maxLines = 2,
                        overflow = TextOverflow.Ellipsis,
                    )
                }
                if (SpatialTranscriptMutationsModel.hasActionableUndeliveredControls(entry)) {
                    val confirmingDelete = confirmDeleteId == entry.id && entry.canDelete && onConfirmDelete != null
                    if (confirmingDelete) {
                        Row(
                            verticalAlignment = Alignment.CenterVertically,
                        ) {
                            SpatialTranscriptActionChip(
                                label = stringResource(R.string.spacepro_cancel),
                                enabled = !busy,
                                onClick = onCancelDelete,
                            )
                            Spacer(Modifier.width(SpatialTokens.DestructiveGap))
                            SpatialGitPillButton(
                                label = stringResource(R.string.spacepro_transcript_undelivered_confirm_delete),
                                tone = SpatialGitButtonTone.DangerSolid,
                                enabled = !busy,
                                onClick = { onConfirmDelete(entry.id) },
                            )
                        }
                    } else {
                        FlowRow(
                            horizontalArrangement = Arrangement.spacedBy(SpatialTokens.GapCozy),
                            verticalArrangement = Arrangement.spacedBy(6.dp),
                        ) {
                            if (entry.canRetry && onRetry != null) {
                                SpatialGitPillButton(
                                    label = stringResource(R.string.spacepro_retry),
                                    tone = SpatialGitButtonTone.Primary,
                                    enabled = !busy,
                                    onClick = { onRetry(entry.id) },
                                )
                            }
                            if (entry.isBackgroundBlocked && onStopBackgroundAndSend != null) {
                                SpatialGitPillButton(
                                    label = stringResource(R.string.spacepro_transcript_stop_bg_and_send),
                                    tone = SpatialGitButtonTone.Primary,
                                    enabled = !busy,
                                    onClick = { onStopBackgroundAndSend(entry.id) },
                                )
                            }
                            if (entry.canDelete && onConfirmDelete != null) {
                                SpatialTranscriptActionChip(
                                    label = stringResource(R.string.spacepro_transcript_undelivered_delete_cta),
                                    enabled = !busy,
                                    onClick = { onRequestDelete(entry.id) },
                                )
                            }
                        }
                    }
                }
            }
        }
    }
}

@OptIn(ExperimentalLayoutApi::class)
@Composable
private fun SpatialPendingEditedSendBanner(
    pending: SpatialPendingEditedSend,
    busy: Boolean,
    onRetrySend: () -> Unit,
    onCopyDraft: () -> Unit,
    onDismiss: () -> Unit,
) {
    val palette = LocalSpatialPalette.current
    val shape = RoundedCornerShape(SpatialTokens.ControlRadius)
    Column(
        modifier = Modifier
            .fillMaxWidth()
            .clip(shape)
            .background(palette.cardSurface)
            .border(1.dp, palette.dangerAccent.copy(alpha = 0.55f), shape)
            .padding(horizontal = 14.dp, vertical = 10.dp),
        verticalArrangement = Arrangement.spacedBy(8.dp),
    ) {
        Text(
            text = stringResource(R.string.spacepro_transcript_edit_send_retry_title),
            style = spatialMetaStyle().copy(fontWeight = FontWeight.SemiBold),
            color = palette.dangerAccent,
        )
        Text(
            text = pending.errorDetail?.takeIf(String::isNotBlank)
                ?: stringResource(R.string.spacepro_transcript_edit_send_retry_body),
            style = spatialMetaStyle(),
            color = palette.primaryInk,
            maxLines = 3,
            overflow = TextOverflow.Ellipsis,
        )
        FlowRow(
            horizontalArrangement = Arrangement.spacedBy(SpatialTokens.GapCozy),
            verticalArrangement = Arrangement.spacedBy(6.dp),
        ) {
            SpatialGitPillButton(
                label = stringResource(R.string.spacepro_transcript_edit_retry_send_cta),
                tone = SpatialGitButtonTone.Primary,
                enabled = !busy,
                onClick = onRetrySend,
            )
            SpatialTranscriptActionChip(
                label = stringResource(R.string.spacepro_chat_copy_cta),
                enabled = !busy,
                onClick = onCopyDraft,
            )
            SpatialTranscriptActionChip(
                label = stringResource(R.string.spacepro_close),
                enabled = !busy,
                onClick = onDismiss,
            )
        }
    }
}

@Composable
private fun SpatialTranscriptMutationFeedbackBanner(
    mutationState: SpatialTranscriptMutationState,
    onDismiss: () -> Unit,
) {
    val palette = LocalSpatialPalette.current
    val isError = mutationState.feedbackErrorKind != null
    val message = when {
        mutationState.feedbackErrorKind == SpatialTranscriptMutationErrorKind.RewindMismatch ->
            stringResource(R.string.spacepro_transcript_err_rewind_mismatch)
        mutationState.feedbackDetail != null && isError -> mutationState.feedbackDetail
        mutationState.feedbackErrorKind != null -> when (mutationState.feedbackErrorKind) {
            SpatialTranscriptMutationErrorKind.HubUnsupported -> stringResource(R.string.spacepro_transcript_err_unsupported)
            SpatialTranscriptMutationErrorKind.NeedsFullDevice -> stringResource(R.string.spacepro_transcript_err_full_device)
            SpatialTranscriptMutationErrorKind.NothingQueued -> stringResource(R.string.spacepro_transcript_err_nothing_queued)
            SpatialTranscriptMutationErrorKind.NodeOutdated -> stringResource(R.string.spacepro_transcript_err_node_outdated)
            SpatialTranscriptMutationErrorKind.RewindMismatch -> stringResource(R.string.spacepro_transcript_err_rewind_mismatch)
            SpatialTranscriptMutationErrorKind.Refused -> stringResource(R.string.spacepro_transcript_err_refused)
            SpatialTranscriptMutationErrorKind.Failed -> stringResource(R.string.spacepro_transcript_err_failed)
        }
        mutationState.feedbackKind != null -> when (mutationState.feedbackKind) {
            SpatialTranscriptMutationNoticeKind.QueueUpdated -> stringResource(R.string.spacepro_transcript_notice_queue_updated)
            SpatialTranscriptMutationNoticeKind.QueueSentNow -> stringResource(R.string.spacepro_transcript_notice_queue_sent_now)
            SpatialTranscriptMutationNoticeKind.UndeliveredRetried -> stringResource(R.string.spacepro_transcript_notice_undelivered_retried)
            SpatialTranscriptMutationNoticeKind.UndeliveredDeleted -> stringResource(R.string.spacepro_transcript_notice_undelivered_deleted)
            SpatialTranscriptMutationNoticeKind.UndeliveredStoppedAndSent -> stringResource(R.string.spacepro_transcript_notice_undelivered_stopped_sent)
            SpatialTranscriptMutationNoticeKind.ForkedSession -> stringResource(R.string.spacepro_transcript_notice_forked)
            SpatialTranscriptMutationNoticeKind.Rewound -> stringResource(R.string.spacepro_transcript_notice_rewound)
            SpatialTranscriptMutationNoticeKind.RewoundWithCode -> stringResource(R.string.spacepro_transcript_notice_rewound_code)
            SpatialTranscriptMutationNoticeKind.EditedMessage -> stringResource(R.string.spacepro_transcript_notice_edited)
            SpatialTranscriptMutationNoticeKind.EditSendPendingRetry -> stringResource(R.string.spacepro_transcript_edit_send_retry_body)
        }
        else -> return
    }
    val shape = RoundedCornerShape(SpatialTokens.ControlRadius)
    Row(
        modifier = Modifier
            .fillMaxWidth()
            .clip(shape)
            .background(palette.cardSurface)
            .border(
                width = 1.dp,
                color = if (isError) palette.dangerAccent.copy(alpha = 0.50f) else palette.accent.copy(alpha = 0.45f),
                shape = shape,
            )
            .padding(horizontal = 14.dp, vertical = 8.dp),
        verticalAlignment = Alignment.CenterVertically,
        horizontalArrangement = Arrangement.spacedBy(SpatialTokens.GapCozy),
    ) {
        Text(
            text = message,
            style = spatialMetaStyle(),
            color = if (isError) palette.dangerAccent else palette.primaryInk,
            modifier = Modifier.weight(1f),
            maxLines = 3,
            overflow = TextOverflow.Ellipsis,
        )
        SpatialTranscriptActionChip(
            label = stringResource(R.string.spacepro_close),
            onClick = onDismiss,
        )
    }
}

/** Compact Cloud Crystal action chip used inside [SpatialTranscriptInspectorBody]. */
@Composable
internal fun SpatialTranscriptActionChip(
    label: String,
    highlighted: Boolean = false,
    enabled: Boolean = true,
    onClick: () -> Unit,
    modifier: Modifier = Modifier,
) {
    val palette = LocalSpatialPalette.current
    val confirmHaptic = rememberSpatialConfirmHaptic()
    val shape = RoundedCornerShape(SpatialTokens.PillRadius)
    val bg = when {
        !enabled -> Color.Transparent
        highlighted -> palette.accent.copy(alpha = if (palette.isDark) 0.24f else 0.12f)
        else -> Color.Transparent
    }
    val border = when {
        !enabled -> palette.subtleBorder.copy(alpha = 0.65f)
        highlighted -> palette.accent.copy(alpha = 0.45f)
        else -> palette.subtleBorder
    }
    val ink = when {
        !enabled -> PicoTheme.colorScheme.labelSecondary.copy(alpha = 0.58f)
        highlighted -> palette.accent
        else -> PicoTheme.colorScheme.labelSecondary
    }

    Row(
        modifier = modifier
            .spatialCompactHitTarget()
            .clip(shape)
            .background(bg)
            .border(1.dp, border, shape)
            .then(if (enabled) Modifier.spatialControlFocus(SpatialTokens.PillRadius) else Modifier)
            .then(if (enabled && !palette.isDark) Modifier.spatialHoverEffect() else Modifier)
            .clickable(enabled = enabled, role = Role.Button) {
                confirmHaptic()
                onClick()
            }
            .padding(horizontal = 10.dp, vertical = 6.dp),
        verticalAlignment = Alignment.CenterVertically,
        horizontalArrangement = Arrangement.Center,
    ) {
        Text(
            text = label,
            style = spatialMetaStyle().copy(fontWeight = if (highlighted) FontWeight.SemiBold else FontWeight.Medium),
            color = ink,
            maxLines = 1,
            overflow = TextOverflow.Ellipsis,
        )
    }
}
