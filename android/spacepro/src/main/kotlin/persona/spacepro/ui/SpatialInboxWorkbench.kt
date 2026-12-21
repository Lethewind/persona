package persona.spacepro.ui

import androidx.compose.foundation.background
import androidx.compose.foundation.border
import androidx.compose.foundation.clickable
import androidx.compose.foundation.layout.Arrangement
import androidx.compose.foundation.layout.Box
import androidx.compose.foundation.layout.Column
import androidx.compose.foundation.layout.ExperimentalLayoutApi
import androidx.compose.foundation.layout.FlowRow
import androidx.compose.foundation.layout.PaddingValues
import androidx.compose.foundation.layout.Row
import androidx.compose.foundation.layout.defaultMinSize
import androidx.compose.foundation.layout.fillMaxWidth
import androidx.compose.foundation.layout.padding
import androidx.compose.foundation.lazy.LazyColumn
import androidx.compose.foundation.lazy.items
import androidx.compose.foundation.lazy.rememberLazyListState
import androidx.compose.foundation.shape.RoundedCornerShape
import androidx.compose.foundation.text.BasicTextField
import androidx.compose.foundation.text.KeyboardActions
import androidx.compose.foundation.text.KeyboardOptions
import androidx.compose.runtime.Composable
import androidx.compose.runtime.LaunchedEffect
import androidx.compose.runtime.getValue
import androidx.compose.runtime.mutableStateMapOf
import androidx.compose.runtime.mutableStateOf
import androidx.compose.runtime.remember
import androidx.compose.runtime.saveable.rememberSaveable
import androidx.compose.runtime.setValue
import androidx.compose.ui.Alignment
import androidx.compose.ui.Modifier
import androidx.compose.ui.draw.clip
import androidx.compose.ui.graphics.Color
import androidx.compose.ui.graphics.SolidColor
import androidx.compose.ui.res.stringResource
import androidx.compose.ui.semantics.Role
import androidx.compose.ui.semantics.semantics
import androidx.compose.ui.semantics.stateDescription
import androidx.compose.ui.text.font.FontWeight
import androidx.compose.ui.text.input.ImeAction
import androidx.compose.ui.text.style.TextOverflow
import androidx.compose.ui.unit.dp
import com.pico.spatial.ui.design.Button
import com.pico.spatial.ui.design.ButtonDefaults
import com.pico.spatial.ui.design.PicoTheme
import com.pico.spatial.ui.design.Text
import com.pico.spatial.ui.foundation.hover.spatialHoverEffect
import persona.spacepro.R
import persona.spacepro.state.InboxItemSummary
import persona.spacepro.state.SpatialInboxModel
import persona.spacepro.state.SpatialInboxThreadState
import persona.spacepro.state.SpatialInboxWorkbenchState

@OptIn(ExperimentalLayoutApi::class)
@Composable
internal fun SpatialInboxWorkbench(
    items: List<InboxItemSummary>,
    doneHistory: List<InboxItemSummary>,
    doneHistoryLoading: Boolean,
    threadsByItemId: Map<String, SpatialInboxThreadState>,
    mutatingIds: Set<String>,
    inboxState: SpatialInboxWorkbenchState = SpatialInboxWorkbenchState(),
    deepCallbacks: InboxDeepCallbacks = InboxDeepCallbacks(),
    hubGeneration: Long = 0L,
    badge: String?,
    loading: Boolean,
    canOpenWeb: Boolean,
    onRefresh: () -> Unit,
    onOpenWebView: () -> Unit,
    onToggleDone: (itemId: String, done: Boolean) -> Unit,
    onLoadThread: (itemId: String, feedId: String?) -> Unit,
    onReply: (itemId: String, feedId: String?, text: String) -> Unit,
    onLoadDoneHistory: () -> Unit,
    modifier: Modifier = Modifier,
) {
    val palette = LocalSpatialPalette.current
    val confirmHaptic = rememberSpatialConfirmHaptic()
    val playSound = rememberSpatialAudioFeedback()
    var filter by rememberSaveable { mutableStateOf(InboxWorkbenchFilter.Open) }
    var expandedId by rememberSaveable { mutableStateOf<String?>(null) }
    val replyDrafts = remember(hubGeneration) { mutableStateMapOf<String, String>() }
    val appliedDraftEpochs = remember(hubGeneration) { mutableStateMapOf<String, Long>() }
    val mergedItems = remember(items, doneHistory, filter) {
        if (filter == InboxWorkbenchFilter.Open || doneHistory.isEmpty()) items
        else {
            val seen = items.mapTo(HashSet(items.size)) { it.id }
            items + doneHistory.filter { it.id !in seen }
        }
    }
    val folders = remember(inboxState.folders, mergedItems) {
        SpatialInboxModel.mergedFolders(inboxState.folders, mergedItems)
    }
    val statusFiltered = remember(mergedItems, filter) { SpatialWorkbenchModel.filterInbox(mergedItems, filter) }
    val visible = remember(statusFiltered, inboxState.folderFilter) {
        SpatialInboxModel.filterByFolder(statusFiltered, inboxState.folderFilter)
    }
    val openVisibleIds = remember(visible) {
        visible.asSequence().filterNot { it.done }.map { it.id }.toList()
    }
    val listState = rememberLazyListState()

    LaunchedEffect(Unit) {
        deepCallbacks.onLoadFolders(false)
    }

    LaunchedEffect(filter) {
        if (filter == InboxWorkbenchFilter.Done) {
            onLoadDoneHistory()
        }
    }

    LaunchedEffect(filter, inboxState.folderFilter) {
        listState.scrollToItem(0)
    }

    LaunchedEffect(hubGeneration, inboxState.draftsByItemId) {
        SpatialInboxModel.reconcileGeneratedDrafts(
            draftsByItemId = inboxState.draftsByItemId,
            appliedEpochs = appliedDraftEpochs,
            replyDrafts = replyDrafts,
        )
    }

    Column(
        modifier = modifier,
        verticalArrangement = Arrangement.spacedBy(SpatialTokens.GapMin),
    ) {
        WorkbenchActionToolbar(
            badge = badge,
            loading = loading || (filter == InboxWorkbenchFilter.Done && doneHistoryLoading),
            canOpenWeb = canOpenWeb,
            onRefresh = onRefresh,
            onOpenWebView = onOpenWebView,
        ) {
            WorkbenchFilterRow(
                labels = listOf(
                    stringResource(R.string.spacepro_inbox_filter_open) to (filter == InboxWorkbenchFilter.Open),
                    stringResource(R.string.spacepro_inbox_filter_done) to (filter == InboxWorkbenchFilter.Done),
                    stringResource(R.string.spacepro_inbox_filter_all) to (filter == InboxWorkbenchFilter.All),
                ),
                onSelectIndex = { idx ->
                    val next = when (idx) {
                        0 -> InboxWorkbenchFilter.Open
                        1 -> InboxWorkbenchFilter.Done
                        else -> InboxWorkbenchFilter.All
                    }
                    if (next != filter) {
                        filter = next
                        val fb = inboxState.feedback
                        if (fb != null && !fb.isError && inboxState.pendingBulkUndo == null) {
                            deepCallbacks.onDismissFeedback()
                        }
                    }
                },
            )
        }

        SpatialInboxHeaderControls(
            inboxState = inboxState,
            folders = folders,
            openVisibleIds = openVisibleIds,
            filter = filter,
            callbacks = deepCallbacks,
        )

        if (inboxState.feedback != null || inboxState.pendingBulkUndo != null) {
            SpatialInboxFeedbackBanner(
                feedback = inboxState.feedback,
                undoToken = inboxState.pendingBulkUndo,
                bulkRunning = inboxState.bulkRunning,
                onUndo = deepCallbacks.onUndoBulk,
                onDismiss = deepCallbacks.onDismissFeedback,
            )
        }

        if (visible.isEmpty()) {
            WorkbenchEmptyCard(
                message = stringResource(
                    if (inboxState.folderFilter.isNotEmpty()) R.string.spacepro_inbox_empty_folder
                    else if (filter == InboxWorkbenchFilter.Done) R.string.spacepro_inbox_empty_done
                    else R.string.spacepro_inbox_empty_open,
                ),
            )
            return
        }

        val expandedLabel = stringResource(R.string.spacepro_state_expanded)
        val collapsedLabel = stringResource(R.string.spacepro_state_collapsed)

        LazyColumn(
            state = listState,
            modifier = Modifier.weight(1f).fillMaxWidth(),
            contentPadding = PaddingValues(bottom = 140.dp),
            verticalArrangement = Arrangement.spacedBy(SpatialTokens.GapCozy),
        ) {
            items(visible, key = { it.id }) { item ->
                val busy = item.id in mutatingIds || item.id in inboxState.actingItemIds || inboxState.bulkRunning
                val expanded = expandedId == item.id
                val thread = threadsByItemId[item.id]
                val draftState = inboxState.draftsByItemId[item.id]
                val toggleExpanded: () -> Unit = {
                    val willExpand = expandedId != item.id
                    expandedId = if (willExpand) item.id else null
                    if (willExpand) onLoadThread(item.id, item.feedId)
                }
                val progressColor = when (item.linkedProgressState) {
                    "waiting_on_you" -> palette.needsYouText
                    "stuck" -> palette.dangerAccent
                    "done_for_review" -> palette.positiveText
                    "working" -> palette.workingText
                    else -> PicoTheme.colorScheme.labelSecondary
                }
                Column(
                    modifier = Modifier
                        .fillMaxWidth()
                        .readingSurface(fill = if (item.unread && !item.done) palette.cardSurface else palette.readingInset)
                        .border(
                            1.dp,
                            if (expanded) palette.accent.copy(alpha = 0.5f) else palette.subtleBorder,
                            RoundedCornerShape(SpatialTokens.CardRadius),
                        )
                        .spatialControlFocus(SpatialTokens.CardRadius)
                        .then(if (!expanded && !palette.isDark) Modifier.spatialHoverEffect() else Modifier)
                        .semantics { stateDescription = if (expanded) expandedLabel else collapsedLabel }
                        .clickable(role = Role.Button, onClick = toggleExpanded)
                        .padding(horizontal = 20.dp, vertical = 16.dp),
                    verticalArrangement = Arrangement.spacedBy(10.dp),
                ) {
                    Row(
                        modifier = Modifier.fillMaxWidth(),
                        verticalAlignment = Alignment.CenterVertically,
                        horizontalArrangement = Arrangement.spacedBy(10.dp),
                    ) {
                        if (item.unread && !item.done) {
                            StatusDot(color = palette.unreadDot, size = 9.dp)
                        }
                        Text(
                            text = item.title,
                            style = spatialSubtitleStyle(),
                            color = PicoTheme.colorScheme.labelPrimary,
                            maxLines = 2,
                            overflow = TextOverflow.Ellipsis,
                            modifier = Modifier.weight(1f),
                        )
                        Button(
                            onClick = {
                                confirmHaptic()
                                playSound(if (item.done) SpatialSoundCue.On else SpatialSoundCue.Success)
                                onToggleDone(item.id, !item.done)
                            },
                            enabled = !busy,
                            size = ButtonDefaults.Regular,
                            modifier = Modifier.spatialCompactHitTarget(),
                            colors = ButtonDefaults.buttonColors(
                                containerColor = palette.controlFill,
                                contentColor = palette.primaryInk,
                            ),
                        ) {
                            Text(
                                text = stringResource(
                                    if (item.done) R.string.spacepro_inbox_reopen else R.string.spacepro_inbox_mark_done,
                                ),
                                style = spatialMetaStyle(),
                                color = palette.primaryInk,
                                maxLines = 1,
                            )
                        }
                    }

                    if (item.preview.isNotBlank()) {
                        Text(
                            text = item.preview,
                            style = spatialBodyStyle(),
                            color = PicoTheme.colorScheme.labelSecondary,
                            maxLines = if (expanded) 8 else 3,
                            overflow = TextOverflow.Ellipsis,
                        )
                    }

                    if (!item.linkedStatusLine.isNullOrBlank()) {
                        Text(
                            text = listOfNotNull(
                                item.linkedLeaderName?.takeIf(String::isNotBlank),
                                item.linkedStatusLine.takeIf(String::isNotBlank),
                            ).joinToString(" · "),
                            style = spatialMetaStyle(),
                            color = progressColor,
                            maxLines = 2,
                            overflow = TextOverflow.Ellipsis,
                        )
                    }

                    FlowRow(
                        horizontalArrangement = Arrangement.spacedBy(8.dp),
                        verticalArrangement = Arrangement.spacedBy(6.dp),
                    ) {
                        val meta = listOfNotNull(
                            item.source.takeIf(String::isNotBlank),
                            item.sender?.takeIf(String::isNotBlank),
                        ).joinToString(" · ")
                        if (meta.isNotBlank()) {
                            Text(
                                text = meta,
                                style = spatialMetaStyle(),
                                color = PicoTheme.colorScheme.labelTertiary,
                                maxLines = 1,
                            )
                        }
                        if (item.unread && !item.done) {
                            WorkbenchTag(stringResource(R.string.spacepro_inbox_unread), palette.positiveText)
                        }
                        item.folder?.takeIf(String::isNotBlank)?.let { folderPath ->
                            WorkbenchTag(folderPath, palette.accent)
                        }
                        if (item.suggestion != null && !item.done) {
                            WorkbenchTag(stringResource(R.string.spacepro_inbox_sug_badge), palette.workingText)
                        }
                        when (item.threadState) {
                            "merged" -> WorkbenchTag(stringResource(R.string.spacepro_inbox_thread_merged), palette.positiveText)
                            "closed" -> WorkbenchTag(stringResource(R.string.spacepro_inbox_thread_closed), PicoTheme.colorScheme.labelSecondary)
                        }
                        if (item.now == "done_superseded" || item.doneBy == "superseded") {
                            WorkbenchTag(stringResource(R.string.spacepro_inbox_done_superseded), PicoTheme.colorScheme.labelTertiary)
                        } else if (item.now == "done_aged_out" || item.doneBy == "aged_out") {
                            WorkbenchTag(stringResource(R.string.spacepro_inbox_done_aged_out), PicoTheme.colorScheme.labelTertiary)
                        }
                    }

                    if (expanded) {
                        val replyDraft = replyDrafts[item.id].orEmpty()
                        LaunchedEffect(item.id, thread?.failedReplyText) {
                            val failedDraft = thread?.failedReplyText
                            if (!failedDraft.isNullOrBlank() && replyDrafts[item.id].isNullOrBlank()) {
                                replyDrafts[item.id] = failedDraft
                            }
                        }
                        Column(
                            modifier = Modifier
                                .fillMaxWidth()
                                .clip(RoundedCornerShape(SpatialTokens.ControlRadius))
                                .background(palette.canvasSurface)
                                .border(1.dp, palette.subtleBorder, RoundedCornerShape(SpatialTokens.ControlRadius))
                                .padding(14.dp),
                            verticalArrangement = Arrangement.spacedBy(10.dp),
                        ) {
                            val activeSuggestion = item.suggestion?.takeIf { !item.done }
                            if (activeSuggestion != null) {
                                SpatialInboxSuggestionCard(
                                    item = item,
                                    suggestion = activeSuggestion,
                                    busy = busy,
                                    callbacks = deepCallbacks,
                                )
                            }
                            SpatialInboxItemDeepControls(
                                item = item,
                                busy = busy,
                                draftState = draftState,
                                folders = folders,
                                personalTodoSections = inboxState.personalTodoSectionsFor(item.manager),
                                personalTodoSectionsError = inboxState.personalTodoSectionsErrorFor(item.manager),
                                actionEpoch = inboxState.actionEpoch,
                                callbacks = deepCallbacks,
                            )
                            if (thread?.loading == true && thread.messages.isEmpty()) {
                                Text(
                                    text = stringResource(R.string.spacepro_inbox_thread_loading),
                                    style = spatialMetaStyle(),
                                    color = PicoTheme.colorScheme.labelSecondary,
                                )
                            } else if (thread != null && thread.messages.isNotEmpty()) {
                                thread.messages.takeLast(6).forEach { msg ->
                                    Column(verticalArrangement = Arrangement.spacedBy(2.dp)) {
                                        if (msg.sender.isNotBlank()) {
                                            Text(
                                                text = msg.sender,
                                                style = spatialMetaStyle().copy(fontWeight = FontWeight.SemiBold),
                                                color = palette.accent,
                                                maxLines = 1,
                                            )
                                        }
                                        Text(
                                            text = msg.text,
                                            style = spatialBodyStyle(),
                                            color = PicoTheme.colorScheme.labelPrimary,
                                        )
                                    }
                                }
                            }

                            if (!thread?.error.isNullOrBlank()) {
                                Row(
                                    modifier = Modifier.fillMaxWidth(),
                                    verticalAlignment = Alignment.CenterVertically,
                                    horizontalArrangement = Arrangement.spacedBy(10.dp),
                                ) {
                                    Text(
                                        text = thread.error.orEmpty(),
                                        style = spatialMetaStyle(),
                                        color = palette.dangerAccent,
                                        modifier = Modifier.weight(1f),
                                    )
                                    val failedDraft = thread.failedReplyText
                                    val retry: () -> Unit = {
                                        if (!thread.replyError.isNullOrBlank() && !failedDraft.isNullOrBlank()) {
                                            onReply(item.id, item.feedId, failedDraft)
                                        } else {
                                            onLoadThread(item.id, item.feedId)
                                        }
                                    }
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

                            val replying = thread?.replying == true
                            val canSendReply = replyDraft.trim().isNotEmpty() && !replying
                            val sendMessage: () -> Unit = {
                                val trimmed = replyDraft.trim()
                                if (trimmed.isNotEmpty() && !replying) {
                                    confirmHaptic()
                                    playSound(SpatialSoundCue.Success)
                                    onReply(item.id, item.feedId, trimmed)
                                    replyDrafts.remove(item.id)
                                    deepCallbacks.onClearGeneratedDraft(item.id)
                                }
                            }
                            Row(
                                modifier = Modifier.fillMaxWidth(),
                                verticalAlignment = Alignment.CenterVertically,
                                horizontalArrangement = Arrangement.spacedBy(10.dp),
                            ) {
                                Box(
                                    modifier = Modifier
                                        .weight(1f)
                                        .defaultMinSize(minHeight = SpatialTokens.CompactHitMin)
                                        .clip(RoundedCornerShape(SpatialTokens.ControlRadius))
                                        .background(palette.readingInset)
                                        .border(1.dp, palette.subtleBorder, RoundedCornerShape(SpatialTokens.ControlRadius))
                                        .padding(horizontal = 12.dp, vertical = 10.dp),
                                    contentAlignment = Alignment.CenterStart,
                                ) {
                                    if (replyDraft.isEmpty()) {
                                        Text(
                                            text = stringResource(R.string.spacepro_inbox_reply_placeholder),
                                            style = spatialMetaStyle(),
                                            color = PicoTheme.colorScheme.labelTertiary,
                                            maxLines = 1,
                                            overflow = TextOverflow.Ellipsis,
                                        )
                                    }
                                    BasicTextField(
                                        value = replyDraft,
                                        onValueChange = { replyDrafts[item.id] = it },
                                        singleLine = true,
                                        textStyle = spatialBodyStyle().copy(color = PicoTheme.colorScheme.labelPrimary),
                                        cursorBrush = SolidColor(palette.accent),
                                        keyboardOptions = KeyboardOptions(imeAction = ImeAction.Send),
                                        keyboardActions = KeyboardActions(onSend = { sendMessage() }),
                                        modifier = Modifier.fillMaxWidth(),
                                    )
                                }
                                Button(
                                    onClick = sendMessage,
                                    enabled = canSendReply,
                                    size = ButtonDefaults.Regular,
                                    modifier = Modifier.spatialCompactHitTarget(),
                                    colors = ButtonDefaults.buttonColors(
                                        containerColor = if (canSendReply) palette.accent else palette.controlFill,
                                        contentColor = if (canSendReply) Color.White else palette.primaryInk,
                                    ),
                                ) {
                                    Text(
                                        text = stringResource(R.string.spacepro_send),
                                        style = spatialMetaStyle(),
                                        color = if (canSendReply) Color.White else palette.primaryInk,
                                        maxLines = 1,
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
