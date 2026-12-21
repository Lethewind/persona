package persona.spacepro.ui

import androidx.compose.foundation.background
import androidx.compose.foundation.border
import androidx.compose.foundation.layout.Arrangement
import androidx.compose.foundation.layout.Column
import androidx.compose.foundation.layout.ExperimentalLayoutApi
import androidx.compose.foundation.layout.FlowRow
import androidx.compose.foundation.layout.Row
import androidx.compose.foundation.layout.Spacer
import androidx.compose.foundation.layout.fillMaxWidth
import androidx.compose.foundation.layout.padding
import androidx.compose.foundation.layout.width
import androidx.compose.foundation.shape.RoundedCornerShape
import androidx.compose.runtime.Composable
import androidx.compose.runtime.Immutable
import androidx.compose.runtime.LaunchedEffect
import androidx.compose.runtime.getValue
import androidx.compose.runtime.mutableStateOf
import androidx.compose.runtime.remember
import androidx.compose.runtime.saveable.rememberSaveable
import androidx.compose.runtime.setValue
import androidx.compose.ui.Alignment
import androidx.compose.ui.Modifier
import androidx.compose.ui.draw.clip
import androidx.compose.ui.res.stringResource
import androidx.compose.ui.text.font.FontWeight
import androidx.compose.ui.text.style.TextOverflow
import androidx.compose.ui.unit.dp
import com.pico.spatial.ui.design.Text
import java.time.Instant
import java.time.ZoneId
import persona.core.contracts.InboxFolder
import persona.core.contracts.InboxFolderMove
import persona.core.contracts.InboxFolders
import persona.core.contracts.InboxSuggestion
import persona.core.contracts.api.InboxBulkAction
import persona.spacepro.R
import persona.spacepro.state.InboxItemSummary
import persona.spacepro.state.SpatialInboxFeedback
import persona.spacepro.state.SpatialInboxItemDraftState
import persona.spacepro.state.SpatialInboxMuteEntry
import persona.spacepro.state.SpatialInboxNoticeKind
import persona.spacepro.state.SpatialInboxUndoToken
import persona.spacepro.state.SpatialInboxWorkbenchState
import persona.spacepro.state.SpatialTodosModel

/** Memoized callback bundle for Wave 36 Deep Inbox Workbench actions. */
@Immutable
data class InboxDeepCallbacks(
    val onDismissFeedback: () -> Unit = {},
    val onCollectNow: () -> Unit = {},
    val onLoadFolders: (force: Boolean) -> Unit = {},
    val onSelectFolderFilter: (filter: String) -> Unit = {},
    val onMoveFolder: (itemId: String, move: InboxFolderMove) -> Unit = { _, _ -> },
    val onDraftReply: (itemId: String, instruction: String) -> Unit = { _, _ -> },
    val onClearGeneratedDraft: (itemId: String) -> Unit = {},
    val onActOnSuggestion: (itemId: String, version: Long, action: String, text: String?) -> Unit = { _, _, _, _ -> },
    val onBulkAction: (itemIds: List<String>, action: InboxBulkAction) -> Unit = { _, _ -> },
    val onUndoBulk: () -> Unit = {},
    val onToggleMutesPanel: (open: Boolean) -> Unit = {},
    val onReloadMutes: () -> Unit = {},
    val onMuteItem: (itemId: String, tag: String) -> Unit = { _, _ -> },
    val onUnmute: (muteId: String, manager: String?) -> Unit = { _, _ -> },
    val onCreateTask: (itemId: String, title: String, notes: String, markDone: Boolean) -> Unit = { _, _, _, _ -> },
    val onLoadPersonalTodoSections: (manager: String?) -> Unit = {},
    val onCreatePersonalTodo: (itemId: String, title: String, dueDate: String?, section: String?) -> Unit = { _, _, _, _ -> },
    val onHandOff: (itemId: String, text: String) -> Unit = { _, _ -> },
)

private enum class InboxItemSubPanel {
    None,
    Draft,
    Folder,
    CreateTask,
    PersonalTodo,
    HandOff,
    Mute,
}

@Composable
internal fun SpatialInboxFeedbackBanner(
    feedback: SpatialInboxFeedback?,
    undoToken: SpatialInboxUndoToken?,
    bulkRunning: Boolean,
    onUndo: () -> Unit,
    onDismiss: () -> Unit,
) {
    if (feedback == null && undoToken == null) return
    val palette = LocalSpatialPalette.current
    val headline = when (feedback?.noticeKind) {
        SpatialInboxNoticeKind.Collected -> stringResource(R.string.spacepro_inbox_notice_collected)
        SpatialInboxNoticeKind.DraftReady -> stringResource(R.string.spacepro_inbox_notice_draft_ready)
        SpatialInboxNoticeKind.SuggestionConfirmed -> stringResource(R.string.spacepro_inbox_notice_sug_confirmed)
        SpatialInboxNoticeKind.SuggestionRejected -> stringResource(R.string.spacepro_inbox_notice_sug_rejected)
        SpatialInboxNoticeKind.SuggestionInstructed -> stringResource(R.string.spacepro_inbox_notice_sug_instructed)
        SpatialInboxNoticeKind.SuggestionStale -> stringResource(R.string.spacepro_inbox_notice_sug_stale)
        SpatialInboxNoticeKind.BulkDone -> if (feedback.skippedCount > 0) {
            stringResource(R.string.spacepro_inbox_notice_bulk_done_skipped, feedback.count, feedback.skippedCount)
        } else {
            stringResource(R.string.spacepro_inbox_notice_bulk_done, feedback.count)
        }
        SpatialInboxNoticeKind.BulkDismissed -> if (feedback.skippedCount > 0) {
            stringResource(R.string.spacepro_inbox_notice_bulk_dismissed_skipped, feedback.count, feedback.skippedCount)
        } else {
            stringResource(R.string.spacepro_inbox_notice_bulk_dismissed, feedback.count)
        }
        SpatialInboxNoticeKind.BulkUndone -> stringResource(R.string.spacepro_inbox_notice_bulk_undone, feedback.count)
        SpatialInboxNoticeKind.FolderMoved -> stringResource(R.string.spacepro_inbox_notice_folder_moved)
        SpatialInboxNoticeKind.Muted -> stringResource(R.string.spacepro_inbox_notice_muted, feedback.count)
        SpatialInboxNoticeKind.Unmuted -> stringResource(R.string.spacepro_inbox_notice_unmuted)
        SpatialInboxNoticeKind.TaskCreated -> stringResource(R.string.spacepro_inbox_notice_task_created)
        SpatialInboxNoticeKind.PersonalTodoCreated -> stringResource(R.string.spacepro_inbox_notice_personal_todo_created)
        SpatialInboxNoticeKind.PersonalTodoSkipped -> stringResource(R.string.spacepro_inbox_notice_personal_todo_skipped)
        SpatialInboxNoticeKind.HandedOff -> stringResource(R.string.spacepro_inbox_notice_handed_off)
        SpatialInboxNoticeKind.Unsupported -> stringResource(R.string.spacepro_inbox_err_unsupported)
        null -> if (feedback != null) {
            stringResource(R.string.spacepro_inbox_err_failed)
        } else {
            val pendingCount = undoToken?.targets?.size ?: 0
            if (undoToken?.action == InboxBulkAction.Dismiss) {
                stringResource(R.string.spacepro_inbox_notice_bulk_dismissed, pendingCount)
            } else {
                stringResource(R.string.spacepro_inbox_notice_bulk_done, pendingCount)
            }
        }
    }
    val isError = feedback?.isError == true
    val fill = if (isError) palette.dangerContainer else palette.readingInset
    val borderColor = if (isError) palette.dangerAccent.copy(alpha = 0.45f) else palette.subtleBorder
    val titleColor = if (isError) palette.dangerAccent else palette.positiveText
    Row(
        modifier = Modifier
            .fillMaxWidth()
            .readingSurface(fill = fill)
            .border(1.dp, borderColor, RoundedCornerShape(SpatialTokens.CardRadius))
            .padding(horizontal = 16.dp, vertical = 12.dp),
        verticalAlignment = Alignment.CenterVertically,
        horizontalArrangement = Arrangement.spacedBy(SpatialTokens.GapCozy),
    ) {
        Column(
            modifier = Modifier.weight(1f),
            verticalArrangement = Arrangement.spacedBy(4.dp),
        ) {
            Text(
                text = headline,
                style = spatialBodyStyle().copy(fontWeight = FontWeight.Medium),
                color = titleColor,
            )
            feedback?.detail?.takeIf(String::isNotBlank)?.let { detail ->
                Text(
                    text = detail,
                    style = spatialMetaStyle(),
                    color = palette.secondaryInk,
                )
            }
        }
        if (undoToken != null) {
            SpatialGitPillButton(
                label = stringResource(R.string.spacepro_inbox_bulk_undo_cta),
                onClick = onUndo,
                enabled = !bulkRunning,
                tone = SpatialGitButtonTone.Primary,
            )
        }
        SpatialGitPillButton(
            label = stringResource(R.string.spacepro_close),
            onClick = onDismiss,
        )
    }
}

@OptIn(ExperimentalLayoutApi::class)
@Composable
internal fun SpatialInboxHeaderControls(
    inboxState: SpatialInboxWorkbenchState,
    folders: List<InboxFolder>,
    openVisibleIds: List<String>,
    filter: InboxWorkbenchFilter,
    callbacks: InboxDeepCallbacks,
) {
    val palette = LocalSpatialPalette.current
    var confirmingCleanup by remember(filter, openVisibleIds.size) { mutableStateOf(false) }

    Column(
        modifier = Modifier.fillMaxWidth(),
        verticalArrangement = Arrangement.spacedBy(SpatialTokens.GapMin),
    ) {
        FlowRow(
            horizontalArrangement = Arrangement.spacedBy(8.dp),
            verticalArrangement = Arrangement.spacedBy(8.dp),
        ) {
            SpatialGitPillButton(
                label = stringResource(
                    if (inboxState.collecting) R.string.spacepro_inbox_collecting_cta
                    else R.string.spacepro_inbox_collect_cta,
                ),
                onClick = callbacks.onCollectNow,
                enabled = !inboxState.collecting,
                tone = SpatialGitButtonTone.Primary,
            )
            if (inboxState.mutesSupported) {
                val muteLabel = if (inboxState.mutes.isNotEmpty()) {
                    stringResource(R.string.spacepro_inbox_mutes_toggle_count, inboxState.mutes.size)
                } else {
                    stringResource(R.string.spacepro_inbox_mutes_toggle)
                }
                SpatialGitPillButton(
                    label = muteLabel,
                    onClick = { callbacks.onToggleMutesPanel(!inboxState.mutesPanelOpen) },
                    tone = if (inboxState.mutesPanelOpen) SpatialGitButtonTone.Primary else SpatialGitButtonTone.Neutral,
                    selected = inboxState.mutesPanelOpen,
                )
            }
            if (filter == InboxWorkbenchFilter.Open && openVisibleIds.isNotEmpty()) {
                SpatialGitPillButton(
                    label = stringResource(R.string.spacepro_inbox_bulk_done_cta, openVisibleIds.size),
                    onClick = {
                        confirmingCleanup = false
                        callbacks.onBulkAction(openVisibleIds, InboxBulkAction.Done)
                    },
                    enabled = !inboxState.bulkRunning,
                )
                if (!confirmingCleanup) {
                    SpatialGitPillButton(
                        label = stringResource(R.string.spacepro_inbox_bulk_dismiss_cta),
                        onClick = { confirmingCleanup = true },
                        enabled = !inboxState.bulkRunning,
                        tone = SpatialGitButtonTone.DangerSubtle,
                    )
                }
            }
        }

        if (confirmingCleanup && filter == InboxWorkbenchFilter.Open && openVisibleIds.isNotEmpty()) {
            Column(
                modifier = Modifier
                    .fillMaxWidth()
                    .clip(RoundedCornerShape(SpatialTokens.ControlRadius))
                    .background(palette.dangerContainer)
                    .border(1.dp, palette.dangerAccent.copy(alpha = 0.45f), RoundedCornerShape(SpatialTokens.ControlRadius))
                    .padding(12.dp),
                verticalArrangement = Arrangement.spacedBy(8.dp),
            ) {
                Text(
                    text = stringResource(R.string.spacepro_inbox_bulk_dismiss_confirm_body, openVisibleIds.size),
                    style = spatialMetaStyle().copy(fontWeight = FontWeight.Medium),
                    color = palette.dangerAccent,
                )
                Row(verticalAlignment = Alignment.CenterVertically) {
                    SpatialGitPillButton(
                        label = stringResource(R.string.spacepro_cancel),
                        onClick = { confirmingCleanup = false },
                        enabled = !inboxState.bulkRunning,
                    )
                    Spacer(Modifier.width(SpatialTokens.DestructiveGap))
                    SpatialGitPillButton(
                        label = stringResource(R.string.spacepro_inbox_bulk_dismiss_confirm_cta),
                        onClick = {
                            confirmingCleanup = false
                            callbacks.onBulkAction(openVisibleIds, InboxBulkAction.Dismiss)
                        },
                        enabled = !inboxState.bulkRunning,
                        tone = SpatialGitButtonTone.DangerSolid,
                    )
                }
            }
        }

        if (folders.isNotEmpty() || inboxState.foldersEnabled || inboxState.folderFilter.isNotEmpty()) {
            FlowRow(
                horizontalArrangement = Arrangement.spacedBy(8.dp),
                verticalArrangement = Arrangement.spacedBy(6.dp),
            ) {
                val allSelected = inboxState.folderFilter.isEmpty()
                SpatialGitPillButton(
                    label = stringResource(R.string.spacepro_inbox_folder_all),
                    onClick = { callbacks.onSelectFolderFilter("") },
                    tone = if (allSelected) SpatialGitButtonTone.Primary else SpatialGitButtonTone.Neutral,
                    selected = allSelected,
                )
                val unfiledSelected = inboxState.folderFilter == InboxFolders.UNFILED_FILTER
                SpatialGitPillButton(
                    label = stringResource(R.string.spacepro_inbox_folder_unfiled),
                    onClick = { callbacks.onSelectFolderFilter(InboxFolders.UNFILED_FILTER) },
                    tone = if (unfiledSelected) SpatialGitButtonTone.Primary else SpatialGitButtonTone.Neutral,
                    selected = unfiledSelected,
                )
                folders.forEach { folder ->
                    val selected = inboxState.folderFilter == folder.path
                    val chipLabel = if (folder.open > 0) "${folder.path} (${folder.open})" else folder.path
                    SpatialGitPillButton(
                        label = chipLabel,
                        onClick = { callbacks.onSelectFolderFilter(folder.path) },
                        tone = if (selected) SpatialGitButtonTone.Primary else SpatialGitButtonTone.Neutral,
                        selected = selected,
                    )
                }
            }
        }

        if (inboxState.mutesPanelOpen) {
            SpatialInboxMutesPanel(
                inboxState = inboxState,
                callbacks = callbacks,
            )
        }
    }
}

@Composable
private fun SpatialInboxMutesPanel(
    inboxState: SpatialInboxWorkbenchState,
    callbacks: InboxDeepCallbacks,
) {
    val palette = LocalSpatialPalette.current
    Column(
        modifier = Modifier
            .fillMaxWidth()
            .readingSurface(fill = palette.readingInset)
            .border(1.dp, palette.subtleBorder, RoundedCornerShape(SpatialTokens.CardRadius))
            .padding(14.dp),
        verticalArrangement = Arrangement.spacedBy(10.dp),
    ) {
        Row(
            modifier = Modifier.fillMaxWidth(),
            verticalAlignment = Alignment.CenterVertically,
            horizontalArrangement = Arrangement.spacedBy(SpatialTokens.GapCozy),
        ) {
            Text(
                text = stringResource(R.string.spacepro_inbox_mutes_heading),
                style = spatialBodyStyle().copy(fontWeight = FontWeight.SemiBold),
                color = palette.primaryInk,
                modifier = Modifier.weight(1f),
            )
            SpatialGitPillButton(
                label = stringResource(R.string.spacepro_workbench_refresh),
                onClick = callbacks.onReloadMutes,
                enabled = !inboxState.mutesLoading,
            )
        }
        if (inboxState.mutesLoading) {
            Text(
                text = stringResource(R.string.spacepro_inbox_mutes_loading),
                style = spatialMetaStyle(),
                color = palette.secondaryInk,
            )
        } else if (!inboxState.mutesError.isNullOrBlank()) {
            Text(
                text = inboxState.mutesError,
                style = spatialMetaStyle(),
                color = palette.dangerAccent,
            )
        } else if (inboxState.mutes.isEmpty()) {
            Text(
                text = stringResource(R.string.spacepro_inbox_mutes_empty),
                style = spatialMetaStyle(),
                color = palette.tertiaryInk,
            )
        } else {
            inboxState.mutes.forEach { mute ->
                SpatialInboxMuteEntryRow(
                    mute = mute,
                    busy = "unmute:${mute.manager.orEmpty()}:${mute.id}" in inboxState.actingItemIds,
                    onUnmute = { callbacks.onUnmute(mute.id, mute.manager) },
                )
            }
        }
    }
}

@Composable
private fun SpatialInboxMuteEntryRow(
    mute: SpatialInboxMuteEntry,
    busy: Boolean,
    onUnmute: () -> Unit,
) {
    val palette = LocalSpatialPalette.current
    var armedUnmute by remember(mute.id, mute.manager) { mutableStateOf(false) }
    val tagLabel = muteTagLabel(mute.tag)
    Column(
        modifier = Modifier
            .fillMaxWidth()
            .clip(RoundedCornerShape(SpatialTokens.ControlRadius))
            .background(palette.cardSurface)
            .border(1.dp, palette.subtleBorder, RoundedCornerShape(SpatialTokens.ControlRadius))
            .padding(12.dp),
        verticalArrangement = Arrangement.spacedBy(8.dp),
    ) {
        Row(
            modifier = Modifier.fillMaxWidth(),
            verticalAlignment = Alignment.CenterVertically,
            horizontalArrangement = Arrangement.spacedBy(10.dp),
        ) {
            Column(modifier = Modifier.weight(1f), verticalArrangement = Arrangement.spacedBy(2.dp)) {
                Text(
                    text = mute.name.ifBlank { mute.value },
                    style = spatialBodyStyle().copy(fontWeight = FontWeight.Medium),
                    color = palette.primaryInk,
                    maxLines = 1,
                    overflow = TextOverflow.Ellipsis,
                )
                val meta = listOfNotNull(
                    mute.sourceName?.takeIf(String::isNotBlank) ?: mute.source.takeIf(String::isNotBlank),
                    tagLabel,
                ).joinToString(" · ")
                Text(
                    text = meta,
                    style = spatialMetaStyle(),
                    color = palette.secondaryInk,
                    maxLines = 1,
                )
            }
            if (!armedUnmute) {
                SpatialGitPillButton(
                    label = stringResource(R.string.spacepro_inbox_unmute_cta),
                    onClick = { armedUnmute = true },
                    enabled = !busy,
                    tone = SpatialGitButtonTone.DangerSubtle,
                )
            }
        }
        if (armedUnmute) {
            Row(verticalAlignment = Alignment.CenterVertically) {
                SpatialGitPillButton(
                    label = stringResource(R.string.spacepro_cancel),
                    onClick = { armedUnmute = false },
                    enabled = !busy,
                )
                Spacer(Modifier.width(SpatialTokens.DestructiveGap))
                SpatialGitPillButton(
                    label = stringResource(R.string.spacepro_inbox_unmute_confirm_cta),
                    onClick = {
                        armedUnmute = false
                        onUnmute()
                    },
                    enabled = !busy,
                    tone = SpatialGitButtonTone.DangerSolid,
                )
            }
        }
    }
}

@OptIn(ExperimentalLayoutApi::class)
@Composable
internal fun SpatialInboxSuggestionCard(
    item: InboxItemSummary,
    suggestion: InboxSuggestion,
    busy: Boolean,
    callbacks: InboxDeepCallbacks,
) {
    val palette = LocalSpatialPalette.current
    var editedText by rememberSaveable(item.id, suggestion.version) { mutableStateOf(suggestion.text) }
    var instructing by rememberSaveable(item.id, suggestion.version) { mutableStateOf(false) }
    var instructionDraft by rememberSaveable(item.id, suggestion.version) { mutableStateOf("") }
    val kindLabel = when (suggestion.kind) {
        "reply" -> stringResource(R.string.spacepro_inbox_sug_kind_reply)
        "agent" -> stringResource(R.string.spacepro_inbox_sug_kind_agent)
        "handoff" -> stringResource(R.string.spacepro_inbox_sug_kind_handoff)
        "todo" -> stringResource(R.string.spacepro_inbox_sug_kind_todo)
        "conclusion" -> stringResource(R.string.spacepro_inbox_sug_kind_conclusion)
        else -> stringResource(R.string.spacepro_inbox_sug_heading)
    }

    Column(
        modifier = Modifier
            .fillMaxWidth()
            .clip(RoundedCornerShape(SpatialTokens.ControlRadius))
            .background(palette.cardSurface)
            .border(1.dp, palette.accent.copy(alpha = 0.4f), RoundedCornerShape(SpatialTokens.ControlRadius))
            .padding(12.dp),
        verticalArrangement = Arrangement.spacedBy(8.dp),
    ) {
        FlowRow(
            horizontalArrangement = Arrangement.spacedBy(8.dp),
            verticalArrangement = Arrangement.spacedBy(4.dp),
        ) {
            Text(
                text = stringResource(R.string.spacepro_inbox_sug_heading),
                style = spatialMetaStyle().copy(fontWeight = FontWeight.SemiBold),
                color = palette.accent,
            )
            WorkbenchTag(label = kindLabel, accent = palette.workingText)
        }
        suggestion.note?.takeIf(String::isNotBlank)?.let { note ->
            Text(
                text = note,
                style = spatialMetaStyle(),
                color = palette.secondaryInk,
            )
        }
        if (suggestion.kind == "reply") {
            SpatialKnowledgeTextInput(
                value = editedText,
                onValueChange = { editedText = it },
                placeholder = stringResource(R.string.spacepro_inbox_sug_reply_placeholder),
                enabled = !busy,
                multiline = true,
            )
        } else if (suggestion.text.isNotBlank()) {
            Text(
                text = suggestion.text,
                style = spatialBodyStyle(),
                color = palette.primaryInk,
            )
        }
        FlowRow(
            horizontalArrangement = Arrangement.spacedBy(8.dp),
            verticalArrangement = Arrangement.spacedBy(6.dp),
        ) {
            val confirmPayload = if (suggestion.kind == "reply" && editedText.trim() != suggestion.text.trim()) {
                editedText.trim()
            } else {
                null
            }
            val canConfirm = !busy && (suggestion.kind != "reply" || editedText.trim().isNotEmpty())
            SpatialGitPillButton(
                label = stringResource(R.string.spacepro_inbox_sug_confirm_cta),
                onClick = {
                    callbacks.onActOnSuggestion(item.id, suggestion.version, "confirm", confirmPayload)
                },
                enabled = canConfirm,
                tone = SpatialGitButtonTone.Primary,
            )
            SpatialGitPillButton(
                label = stringResource(R.string.spacepro_inbox_sug_instruct_cta),
                onClick = { instructing = !instructing },
                enabled = !busy,
                tone = if (instructing) SpatialGitButtonTone.Primary else SpatialGitButtonTone.Neutral,
                selected = instructing,
            )
            SpatialGitPillButton(
                label = stringResource(R.string.spacepro_inbox_sug_reject_cta),
                onClick = {
                    callbacks.onActOnSuggestion(item.id, suggestion.version, "reject", null)
                },
                enabled = !busy,
                tone = SpatialGitButtonTone.DangerSubtle,
            )
        }
        if (instructing) {
            Column(verticalArrangement = Arrangement.spacedBy(8.dp)) {
                SpatialKnowledgeTextInput(
                    value = instructionDraft,
                    onValueChange = { instructionDraft = it },
                    placeholder = stringResource(R.string.spacepro_inbox_sug_instruct_placeholder),
                    enabled = !busy,
                )
                Row(horizontalArrangement = Arrangement.spacedBy(SpatialTokens.GapCozy)) {
                    SpatialGitPillButton(
                        label = stringResource(R.string.spacepro_cancel),
                        onClick = {
                            instructing = false
                            instructionDraft = ""
                        },
                        enabled = !busy,
                    )
                    SpatialGitPillButton(
                        label = stringResource(R.string.spacepro_inbox_sug_instruct_send_cta),
                        onClick = {
                            callbacks.onActOnSuggestion(item.id, suggestion.version, "instruct", instructionDraft)
                            instructing = false
                            instructionDraft = ""
                        },
                        enabled = !busy && instructionDraft.trim().isNotEmpty(),
                        tone = SpatialGitButtonTone.Primary,
                    )
                }
            }
        }
    }
}

@OptIn(ExperimentalLayoutApi::class)
@Composable
internal fun SpatialInboxItemDeepControls(
    item: InboxItemSummary,
    busy: Boolean,
    draftState: SpatialInboxItemDraftState?,
    folders: List<InboxFolder>,
    personalTodoSections: List<String>,
    personalTodoSectionsError: String? = null,
    actionEpoch: Long,
    callbacks: InboxDeepCallbacks,
) {
    val palette = LocalSpatialPalette.current
    var activePanel by rememberSaveable(item.id) { mutableStateOf(InboxItemSubPanel.None) }
    var draftInstruction by rememberSaveable(item.id) { mutableStateOf("") }
    var customFolder by rememberSaveable(item.id) { mutableStateOf("") }
    var taskTitle by rememberSaveable(item.id) { mutableStateOf(item.title) }
    var taskNotes by rememberSaveable(item.id) { mutableStateOf("") }
    var taskMarkDone by rememberSaveable(item.id) { mutableStateOf(false) }
    var personalTitle by rememberSaveable(item.id) { mutableStateOf(item.title) }
    var personalDue by rememberSaveable(item.id) { mutableStateOf("") }
    var personalDueError by remember(item.id) { mutableStateOf(false) }
    var personalSection by rememberSaveable(item.id) { mutableStateOf("") }
    var handOffText by rememberSaveable(item.id) { mutableStateOf("") }
    var armedMuteTag by remember(item.id) { mutableStateOf<String?>(null) }
    var lastSeenEpoch by remember(item.id) { mutableStateOf(actionEpoch) }

    LaunchedEffect(actionEpoch) {
        if (actionEpoch != lastSeenEpoch) {
            lastSeenEpoch = actionEpoch
            activePanel = InboxItemSubPanel.None
            armedMuteTag = null
        }
    }

    val drafting = draftState?.drafting == true

    Column(
        modifier = Modifier.fillMaxWidth(),
        verticalArrangement = Arrangement.spacedBy(8.dp),
    ) {
        FlowRow(
            horizontalArrangement = Arrangement.spacedBy(8.dp),
            verticalArrangement = Arrangement.spacedBy(6.dp),
        ) {
            SpatialGitPillButton(
                label = stringResource(
                    if (drafting) R.string.spacepro_inbox_drafting_cta
                    else R.string.spacepro_inbox_draft_cta,
                ),
                onClick = {
                    activePanel = if (activePanel == InboxItemSubPanel.Draft) InboxItemSubPanel.None else InboxItemSubPanel.Draft
                },
                enabled = !busy && !drafting,
                tone = if (activePanel == InboxItemSubPanel.Draft) SpatialGitButtonTone.Primary else SpatialGitButtonTone.Neutral,
                selected = activePanel == InboxItemSubPanel.Draft,
            )
            SpatialGitPillButton(
                label = item.folder?.let { stringResource(R.string.spacepro_inbox_folder_chip_value, it) }
                    ?: stringResource(R.string.spacepro_inbox_folder_action_cta),
                onClick = {
                    activePanel = if (activePanel == InboxItemSubPanel.Folder) InboxItemSubPanel.None else InboxItemSubPanel.Folder
                },
                enabled = !busy,
                tone = if (activePanel == InboxItemSubPanel.Folder) SpatialGitButtonTone.Primary else SpatialGitButtonTone.Neutral,
                selected = activePanel == InboxItemSubPanel.Folder,
            )
            SpatialGitPillButton(
                label = stringResource(R.string.spacepro_inbox_create_task_cta),
                onClick = {
                    if (activePanel == InboxItemSubPanel.CreateTask) {
                        activePanel = InboxItemSubPanel.None
                    } else {
                        taskTitle = item.title
                        taskNotes = ""
                        taskMarkDone = false
                        activePanel = InboxItemSubPanel.CreateTask
                    }
                },
                enabled = !busy,
                tone = if (activePanel == InboxItemSubPanel.CreateTask) SpatialGitButtonTone.Primary else SpatialGitButtonTone.Neutral,
                selected = activePanel == InboxItemSubPanel.CreateTask,
            )
            SpatialGitPillButton(
                label = stringResource(R.string.spacepro_inbox_create_personal_todo_cta),
                onClick = {
                    if (activePanel == InboxItemSubPanel.PersonalTodo) {
                        activePanel = InboxItemSubPanel.None
                    } else {
                        personalTitle = item.title
                        personalDue = ""
                        personalDueError = false
                        personalSection = ""
                        callbacks.onLoadPersonalTodoSections(item.manager)
                        activePanel = InboxItemSubPanel.PersonalTodo
                    }
                },
                enabled = !busy,
                tone = if (activePanel == InboxItemSubPanel.PersonalTodo) SpatialGitButtonTone.Primary else SpatialGitButtonTone.Neutral,
                selected = activePanel == InboxItemSubPanel.PersonalTodo,
            )
            SpatialGitPillButton(
                label = stringResource(R.string.spacepro_inbox_handoff_cta),
                onClick = {
                    activePanel = if (activePanel == InboxItemSubPanel.HandOff) InboxItemSubPanel.None else InboxItemSubPanel.HandOff
                },
                enabled = !busy,
                tone = if (activePanel == InboxItemSubPanel.HandOff) SpatialGitButtonTone.Primary else SpatialGitButtonTone.Neutral,
                selected = activePanel == InboxItemSubPanel.HandOff,
            )
            if (item.muteOptions.isNotEmpty()) {
                SpatialGitPillButton(
                    label = stringResource(R.string.spacepro_inbox_mute_action_cta),
                    onClick = {
                        armedMuteTag = null
                        activePanel = if (activePanel == InboxItemSubPanel.Mute) InboxItemSubPanel.None else InboxItemSubPanel.Mute
                    },
                    enabled = !busy,
                    tone = if (activePanel == InboxItemSubPanel.Mute) SpatialGitButtonTone.DangerSubtle else SpatialGitButtonTone.Neutral,
                    selected = activePanel == InboxItemSubPanel.Mute,
                )
            }
        }

        if (!draftState?.error.isNullOrBlank()) {
            Text(
                text = draftState.error,
                style = spatialMetaStyle(),
                color = palette.dangerAccent,
            )
        }

        when (activePanel) {
            InboxItemSubPanel.None -> Unit

            InboxItemSubPanel.Draft -> {
                Column(
                    modifier = Modifier
                        .fillMaxWidth()
                        .clip(RoundedCornerShape(SpatialTokens.ControlRadius))
                        .background(palette.readingInset)
                        .border(1.dp, palette.subtleBorder, RoundedCornerShape(SpatialTokens.ControlRadius))
                        .padding(12.dp),
                    verticalArrangement = Arrangement.spacedBy(8.dp),
                ) {
                    Text(
                        text = stringResource(R.string.spacepro_inbox_draft_hint),
                        style = spatialMetaStyle(),
                        color = palette.secondaryInk,
                    )
                    SpatialKnowledgeTextInput(
                        value = draftInstruction,
                        onValueChange = { draftInstruction = it },
                        placeholder = stringResource(R.string.spacepro_inbox_draft_instruction_placeholder),
                        enabled = !drafting,
                    )
                    Row(horizontalArrangement = Arrangement.spacedBy(SpatialTokens.GapCozy)) {
                        SpatialGitPillButton(
                            label = stringResource(R.string.spacepro_cancel),
                            onClick = { activePanel = InboxItemSubPanel.None },
                            enabled = !drafting,
                        )
                        SpatialGitPillButton(
                            label = stringResource(
                                if (drafting) R.string.spacepro_inbox_drafting_cta
                                else R.string.spacepro_inbox_draft_generate_cta,
                            ),
                            onClick = {
                                callbacks.onDraftReply(item.id, draftInstruction)
                                draftInstruction = ""
                                activePanel = InboxItemSubPanel.None
                            },
                            enabled = !drafting,
                            tone = SpatialGitButtonTone.Primary,
                        )
                    }
                }
            }

            InboxItemSubPanel.Folder -> {
                Column(
                    modifier = Modifier
                        .fillMaxWidth()
                        .clip(RoundedCornerShape(SpatialTokens.ControlRadius))
                        .background(palette.readingInset)
                        .border(1.dp, palette.subtleBorder, RoundedCornerShape(SpatialTokens.ControlRadius))
                        .padding(12.dp),
                    verticalArrangement = Arrangement.spacedBy(8.dp),
                ) {
                    Text(
                        text = stringResource(R.string.spacepro_inbox_folder_move_heading),
                        style = spatialMetaStyle().copy(fontWeight = FontWeight.SemiBold),
                        color = palette.secondaryInk,
                    )
                    FlowRow(
                        horizontalArrangement = Arrangement.spacedBy(8.dp),
                        verticalArrangement = Arrangement.spacedBy(6.dp),
                    ) {
                        SpatialGitPillButton(
                            label = stringResource(R.string.spacepro_inbox_folder_unfiled),
                            onClick = { callbacks.onMoveFolder(item.id, InboxFolderMove.Unfiled) },
                            enabled = !busy,
                            tone = if (item.folder == null && item.folderBy == "user") SpatialGitButtonTone.Primary else SpatialGitButtonTone.Neutral,
                            selected = item.folder == null && item.folderBy == "user",
                        )
                        SpatialGitPillButton(
                            label = stringResource(R.string.spacepro_inbox_folder_let_ai),
                            onClick = { callbacks.onMoveFolder(item.id, InboxFolderMove.LetAiDecide) },
                            enabled = !busy,
                        )
                        folders.forEach { folder ->
                            val selected = item.folder == folder.path
                            SpatialGitPillButton(
                                label = folder.path,
                                onClick = { callbacks.onMoveFolder(item.id, InboxFolderMove.Set(folder.path)) },
                                enabled = !busy,
                                tone = if (selected) SpatialGitButtonTone.Primary else SpatialGitButtonTone.Neutral,
                                selected = selected,
                            )
                        }
                    }
                    Row(
                        modifier = Modifier.fillMaxWidth(),
                        verticalAlignment = Alignment.CenterVertically,
                        horizontalArrangement = Arrangement.spacedBy(8.dp),
                    ) {
                        SpatialKnowledgeTextInput(
                            value = customFolder,
                            onValueChange = { customFolder = it },
                            placeholder = stringResource(R.string.spacepro_inbox_folder_custom_placeholder),
                            enabled = !busy,
                            modifier = Modifier.weight(1f),
                        )
                        val normalized = InboxFolders.normalizeFolder(customFolder)
                        SpatialGitPillButton(
                            label = stringResource(R.string.spacepro_inbox_folder_apply_cta),
                            onClick = {
                                if (normalized.isNotEmpty()) {
                                    callbacks.onMoveFolder(item.id, InboxFolderMove.Set(normalized))
                                    customFolder = ""
                                }
                            },
                            enabled = !busy && normalized.isNotEmpty(),
                            tone = SpatialGitButtonTone.Primary,
                        )
                    }
                }
            }

            InboxItemSubPanel.CreateTask -> {
                Column(
                    modifier = Modifier
                        .fillMaxWidth()
                        .clip(RoundedCornerShape(SpatialTokens.ControlRadius))
                        .background(palette.readingInset)
                        .border(1.dp, palette.subtleBorder, RoundedCornerShape(SpatialTokens.ControlRadius))
                        .padding(12.dp),
                    verticalArrangement = Arrangement.spacedBy(8.dp),
                ) {
                    Text(
                        text = stringResource(R.string.spacepro_inbox_create_task_heading),
                        style = spatialMetaStyle().copy(fontWeight = FontWeight.SemiBold),
                        color = palette.secondaryInk,
                    )
                    SpatialKnowledgeTextInput(
                        value = taskTitle,
                        onValueChange = { taskTitle = it },
                        placeholder = stringResource(R.string.spacepro_inbox_task_title_placeholder),
                        enabled = !busy,
                    )
                    SpatialKnowledgeTextInput(
                        value = taskNotes,
                        onValueChange = { taskNotes = it },
                        placeholder = stringResource(R.string.spacepro_inbox_task_notes_placeholder),
                        enabled = !busy,
                        multiline = true,
                    )
                    FlowRow(
                        horizontalArrangement = Arrangement.spacedBy(8.dp),
                        verticalArrangement = Arrangement.spacedBy(6.dp),
                    ) {
                        SpatialGitPillButton(
                            label = stringResource(R.string.spacepro_inbox_task_mark_done_toggle),
                            onClick = { taskMarkDone = !taskMarkDone },
                            enabled = !busy,
                            tone = if (taskMarkDone) SpatialGitButtonTone.Primary else SpatialGitButtonTone.Neutral,
                            selected = taskMarkDone,
                        )
                        SpatialGitPillButton(
                            label = stringResource(R.string.spacepro_cancel),
                            onClick = { activePanel = InboxItemSubPanel.None },
                            enabled = !busy,
                        )
                        SpatialGitPillButton(
                            label = stringResource(R.string.spacepro_inbox_create_task_submit_cta),
                            onClick = { callbacks.onCreateTask(item.id, taskTitle, taskNotes, taskMarkDone) },
                            enabled = !busy && taskTitle.trim().isNotEmpty(),
                            tone = SpatialGitButtonTone.Primary,
                        )
                    }
                }
            }

            InboxItemSubPanel.PersonalTodo -> {
                val zone = remember { ZoneId.systemDefault() }
                val presets = remember { SpatialTodosModel.duePresets(Instant.now(), zone) }
                Column(
                    modifier = Modifier
                        .fillMaxWidth()
                        .clip(RoundedCornerShape(SpatialTokens.ControlRadius))
                        .background(palette.readingInset)
                        .border(1.dp, palette.subtleBorder, RoundedCornerShape(SpatialTokens.ControlRadius))
                        .padding(12.dp),
                    verticalArrangement = Arrangement.spacedBy(8.dp),
                ) {
                    Text(
                        text = stringResource(R.string.spacepro_inbox_create_personal_todo_heading),
                        style = spatialMetaStyle().copy(fontWeight = FontWeight.SemiBold),
                        color = palette.secondaryInk,
                    )
                    SpatialKnowledgeTextInput(
                        value = personalTitle,
                        onValueChange = { personalTitle = it },
                        placeholder = stringResource(R.string.spacepro_inbox_personal_todo_title_placeholder),
                        enabled = !busy,
                    )
                    FlowRow(
                        horizontalArrangement = Arrangement.spacedBy(8.dp),
                        verticalArrangement = Arrangement.spacedBy(6.dp),
                    ) {
                        val dueChoices = listOf(
                            presets.today.toString() to stringResource(R.string.spacepro_todo_due_today),
                            presets.tomorrow.toString() to stringResource(R.string.spacepro_todo_due_tomorrow),
                            presets.nextWeek.toString() to stringResource(R.string.spacepro_todo_due_next_week),
                            "" to stringResource(R.string.spacepro_todo_due_clear),
                        )
                        dueChoices.forEach { (iso, label) ->
                            val selected = personalDue == iso && iso.isNotEmpty()
                            SpatialGitPillButton(
                                label = label,
                                onClick = {
                                    personalDue = iso
                                    personalDueError = false
                                },
                                enabled = !busy,
                                tone = if (selected) SpatialGitButtonTone.Primary else SpatialGitButtonTone.Neutral,
                                selected = selected,
                            )
                        }
                    }
                    SpatialKnowledgeTextInput(
                        value = personalDue,
                        onValueChange = {
                            personalDue = it
                            personalDueError = false
                        },
                        placeholder = stringResource(R.string.spacepro_todo_due_input_placeholder),
                        enabled = !busy,
                    )
                    if (personalDueError) {
                        Text(
                            text = stringResource(R.string.spacepro_todo_due_invalid),
                            style = spatialMetaStyle(),
                            color = palette.dangerAccent,
                        )
                    }
                    if (personalTodoSections.isNotEmpty()) {
                        FlowRow(
                            horizontalArrangement = Arrangement.spacedBy(8.dp),
                            verticalArrangement = Arrangement.spacedBy(6.dp),
                        ) {
                            personalTodoSections.forEach { sec ->
                                val selected = personalSection == sec
                                SpatialGitPillButton(
                                    label = sec,
                                    onClick = { personalSection = if (selected) "" else sec },
                                    enabled = !busy,
                                    tone = if (selected) SpatialGitButtonTone.Primary else SpatialGitButtonTone.Neutral,
                                    selected = selected,
                                )
                            }
                        }
                    }
                    if (!personalTodoSectionsError.isNullOrBlank()) {
                        Row(
                            horizontalArrangement = Arrangement.spacedBy(SpatialTokens.GapCozy),
                            verticalAlignment = Alignment.CenterVertically,
                        ) {
                            Text(
                                text = personalTodoSectionsError,
                                style = spatialMetaStyle(),
                                color = palette.dangerAccent,
                                maxLines = 2,
                                overflow = TextOverflow.Ellipsis,
                                modifier = Modifier.weight(1f, fill = false),
                            )
                            SpatialGitPillButton(
                                label = stringResource(R.string.spacepro_retry),
                                onClick = { callbacks.onLoadPersonalTodoSections(item.manager) },
                                enabled = !busy,
                            )
                        }
                    }
                    Row(horizontalArrangement = Arrangement.spacedBy(SpatialTokens.GapCozy)) {
                        SpatialGitPillButton(
                            label = stringResource(R.string.spacepro_cancel),
                            onClick = { activePanel = InboxItemSubPanel.None },
                            enabled = !busy,
                        )
                        SpatialGitPillButton(
                            label = stringResource(R.string.spacepro_inbox_create_personal_todo_submit_cta),
                            onClick = {
                                val trimmedDue = personalDue.trim()
                                if (trimmedDue.isNotEmpty() && SpatialTodosModel.parseIsoDateStrict(trimmedDue) == null) {
                                    personalDueError = true
                                } else {
                                    personalDueError = false
                                    callbacks.onCreatePersonalTodo(
                                        item.id,
                                        personalTitle,
                                        trimmedDue.takeIf(String::isNotEmpty),
                                        personalSection.takeIf(String::isNotEmpty),
                                    )
                                }
                            },
                            enabled = !busy && personalTitle.trim().isNotEmpty(),
                            tone = SpatialGitButtonTone.Primary,
                        )
                    }
                }
            }

            InboxItemSubPanel.HandOff -> {
                Column(
                    modifier = Modifier
                        .fillMaxWidth()
                        .clip(RoundedCornerShape(SpatialTokens.ControlRadius))
                        .background(palette.readingInset)
                        .border(1.dp, palette.subtleBorder, RoundedCornerShape(SpatialTokens.ControlRadius))
                        .padding(12.dp),
                    verticalArrangement = Arrangement.spacedBy(8.dp),
                ) {
                    Text(
                        text = stringResource(R.string.spacepro_inbox_handoff_heading),
                        style = spatialMetaStyle().copy(fontWeight = FontWeight.SemiBold),
                        color = palette.secondaryInk,
                    )
                    SpatialKnowledgeTextInput(
                        value = handOffText,
                        onValueChange = { handOffText = it },
                        placeholder = stringResource(R.string.spacepro_inbox_handoff_placeholder),
                        enabled = !busy,
                        multiline = true,
                    )
                    Row(horizontalArrangement = Arrangement.spacedBy(SpatialTokens.GapCozy)) {
                        SpatialGitPillButton(
                            label = stringResource(R.string.spacepro_cancel),
                            onClick = { activePanel = InboxItemSubPanel.None },
                            enabled = !busy,
                        )
                        SpatialGitPillButton(
                            label = stringResource(R.string.spacepro_inbox_handoff_submit_cta),
                            onClick = {
                                callbacks.onHandOff(item.id, handOffText)
                                handOffText = ""
                            },
                            enabled = !busy && handOffText.trim().isNotEmpty(),
                            tone = SpatialGitButtonTone.Primary,
                        )
                    }
                }
            }

            InboxItemSubPanel.Mute -> {
                Column(
                    modifier = Modifier
                        .fillMaxWidth()
                        .clip(RoundedCornerShape(SpatialTokens.ControlRadius))
                        .background(palette.dangerContainer)
                        .border(1.dp, palette.dangerAccent.copy(alpha = 0.45f), RoundedCornerShape(SpatialTokens.ControlRadius))
                        .padding(12.dp),
                    verticalArrangement = Arrangement.spacedBy(8.dp),
                ) {
                    Text(
                        text = stringResource(R.string.spacepro_inbox_mute_heading),
                        style = spatialMetaStyle().copy(fontWeight = FontWeight.SemiBold),
                        color = palette.dangerAccent,
                    )
                    FlowRow(
                        horizontalArrangement = Arrangement.spacedBy(8.dp),
                        verticalArrangement = Arrangement.spacedBy(6.dp),
                    ) {
                        item.muteOptions.forEach { opt ->
                            val selected = armedMuteTag == opt.tag
                            val optLabel = "${muteTagLabel(opt.tag)}: ${opt.shortName}"
                            SpatialGitPillButton(
                                label = optLabel,
                                onClick = { armedMuteTag = if (selected) null else opt.tag },
                                enabled = !busy,
                                tone = if (selected) SpatialGitButtonTone.DangerSolid else SpatialGitButtonTone.DangerSubtle,
                                selected = selected,
                            )
                        }
                    }
                    armedMuteTag?.let { chosenTag ->
                        val chosenOpt = item.muteOptions.firstOrNull { it.tag == chosenTag }
                        Text(
                            text = stringResource(
                                R.string.spacepro_inbox_mute_confirm_body,
                                chosenOpt?.shortName ?: chosenTag,
                            ),
                            style = spatialMetaStyle(),
                            color = palette.dangerAccent,
                        )
                        Row(verticalAlignment = Alignment.CenterVertically) {
                            SpatialGitPillButton(
                                label = stringResource(R.string.spacepro_cancel),
                                onClick = { armedMuteTag = null },
                                enabled = !busy,
                            )
                            Spacer(Modifier.width(SpatialTokens.DestructiveGap))
                            SpatialGitPillButton(
                                label = stringResource(R.string.spacepro_inbox_mute_confirm_cta),
                                onClick = {
                                    armedMuteTag = null
                                    callbacks.onMuteItem(item.id, chosenTag)
                                },
                                enabled = !busy,
                                tone = SpatialGitButtonTone.DangerSolid,
                            )
                        }
                    }
                }
            }
        }
    }
}

@Composable
private fun muteTagLabel(tag: String): String = when (tag.trim().lowercase()) {
    "repo" -> stringResource(R.string.spacepro_inbox_mute_tag_repo)
    "chat" -> stringResource(R.string.spacepro_inbox_mute_tag_chat)
    else -> stringResource(R.string.spacepro_inbox_mute_tag_sender)
}
