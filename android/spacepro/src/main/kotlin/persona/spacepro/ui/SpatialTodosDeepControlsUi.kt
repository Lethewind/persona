package persona.spacepro.ui

import androidx.compose.foundation.background
import androidx.compose.foundation.border
import androidx.compose.foundation.layout.Arrangement
import androidx.compose.foundation.layout.Box
import androidx.compose.foundation.layout.Column
import androidx.compose.foundation.layout.ExperimentalLayoutApi
import androidx.compose.foundation.layout.FlowRow
import androidx.compose.foundation.layout.Row
import androidx.compose.foundation.layout.fillMaxWidth
import androidx.compose.foundation.layout.padding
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
import androidx.compose.ui.semantics.semantics
import androidx.compose.ui.semantics.stateDescription
import androidx.compose.ui.text.font.FontWeight
import androidx.compose.ui.text.style.TextDecoration
import androidx.compose.ui.text.style.TextOverflow
import androidx.compose.ui.unit.dp
import com.pico.spatial.ui.design.Button
import com.pico.spatial.ui.design.ButtonDefaults
import com.pico.spatial.ui.design.Text
import java.time.LocalDate
import java.time.ZoneId
import persona.core.contracts.Todo
import persona.core.domain.tasks.PendingDecisionItem
import persona.spacepro.R
import persona.spacepro.state.SpatialTodoFeedback
import persona.spacepro.state.SpatialTodoNoticeKind
import persona.spacepro.state.SpatialTodosModel
import persona.spacepro.state.SpatialTodosWorkbenchState

/** Callbacks for Wave 35 Deep Todos Workbench controls. */
@Immutable
data class TodosDeepCallbacks(
    val onDismissFeedback: () -> Unit = {},
    val onUpdateDetails: (todoId: String, title: String, notes: String) -> Unit = { _, _, _ -> },
    val onSetPriority: (todoId: String, priority: String) -> Unit = { _, _ -> },
    val onSetDueDay: (todoId: String, day: LocalDate) -> Unit = { _, _ -> },
    val onClearDue: (todoId: String) -> Unit = {},
    val onSetSeen: (todoId: String, seen: Boolean) -> Unit = { _, _ -> },
    val onDeleteTodo: (todoId: String) -> Unit = {},
    val onLoadMoreHistory: () -> Unit = {},
    val onLoadDecisions: (todoId: String, force: Boolean) -> Unit = { _, _ -> },
    val onAddDecision: (
        todoId: String,
        question: String,
        choice: String,
        reason: String,
        supersedesId: String,
    ) -> Unit = { _, _, _, _, _ -> },
    val onSetBatchQueueOpen: (Boolean) -> Unit = {},
    val onStageBatchOption: (roundKey: String, option: String?) -> Unit = { _, _ -> },
    val onStageBatchReply: (roundKey: String, reply: String) -> Unit = { _, _ -> },
    val onSubmitBatch: () -> Unit = {},
    val onCheckWatch: (todoId: String, parkAt: String) -> Unit = { _, _ -> },
    val onStopWatch: (todoId: String, parkAt: String) -> Unit = { _, _ -> },
)

@Composable
internal fun SpatialTodoFeedbackBanner(
    feedback: SpatialTodoFeedback,
    onDismiss: () -> Unit,
) {
    val palette = LocalSpatialPalette.current
    val headline = when (feedback.noticeKind) {
        SpatialTodoNoticeKind.Saved -> stringResource(R.string.spacepro_todo_notice_saved)
        SpatialTodoNoticeKind.PriorityUpdated -> stringResource(R.string.spacepro_todo_notice_priority)
        SpatialTodoNoticeKind.DueUpdated -> stringResource(R.string.spacepro_todo_notice_due_set)
        SpatialTodoNoticeKind.DueCleared -> stringResource(R.string.spacepro_todo_notice_due_cleared)
        SpatialTodoNoticeKind.SeenUpdated -> stringResource(R.string.spacepro_todo_notice_seen)
        SpatialTodoNoticeKind.Deleted -> stringResource(R.string.spacepro_todo_notice_deleted)
        SpatialTodoNoticeKind.HistoryLoaded -> stringResource(R.string.spacepro_todo_notice_history_loaded, feedback.count)
        SpatialTodoNoticeKind.HistoryUpToDate -> stringResource(R.string.spacepro_todo_notice_history_up_to_date)
        SpatialTodoNoticeKind.DecisionRecorded -> stringResource(R.string.spacepro_todo_notice_decision_saved)
        SpatialTodoNoticeKind.BatchSubmitted -> stringResource(R.string.spacepro_todo_notice_batch_ok, feedback.count)
        SpatialTodoNoticeKind.BatchPartial -> stringResource(
            R.string.spacepro_todo_notice_batch_partial,
            feedback.count,
            feedback.failedCount,
        )
        SpatialTodoNoticeKind.WatchChecked -> stringResource(R.string.spacepro_todo_notice_watch_checked)
        SpatialTodoNoticeKind.WatchStopped -> stringResource(R.string.spacepro_todo_notice_watch_stopped)
        SpatialTodoNoticeKind.Unsupported -> stringResource(R.string.spacepro_todo_err_unsupported)
        null -> stringResource(R.string.spacepro_todo_err_failed)
    }
    val fill = if (feedback.isError) palette.dangerContainer else palette.readingInset
    val borderColor = if (feedback.isError) palette.dangerAccent.copy(alpha = 0.45f) else palette.subtleBorder
    val titleColor = if (feedback.isError) palette.dangerAccent else palette.positiveText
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
                style = spatialMetaStyle().copy(fontWeight = FontWeight.SemiBold),
                color = titleColor,
            )
            if (!feedback.detail.isNullOrBlank()) {
                Text(
                    text = feedback.detail,
                    style = spatialMetaStyle(),
                    color = palette.secondaryInk,
                )
            }
        }
        SpatialGitPillButton(
            label = stringResource(R.string.spacepro_close),
            onClick = onDismiss,
        )
    }
}

@OptIn(ExperimentalLayoutApi::class)
@Composable
internal fun SpatialTodoBatchDecisionsPanel(
    items: List<PendingDecisionItem>,
    todosState: SpatialTodosWorkbenchState,
    callbacks: TodosDeepCallbacks,
) {
    if (items.isEmpty()) return
    val palette = LocalSpatialPalette.current
    val open = todosState.batchQueueOpen
    val expandedState = stringResource(
        if (open) R.string.spacepro_state_expanded else R.string.spacepro_state_collapsed,
    )
    val stagedCount = remember(items, todosState.batchDraftsByRoundKey) {
        items.count { todosState.batchDraftsByRoundKey[it.roundKey]?.isReady == true }
    }

    Column(
        modifier = Modifier
            .fillMaxWidth()
            .readingSurface(fill = palette.readingInset)
            .border(1.dp, palette.accent.copy(alpha = 0.45f), RoundedCornerShape(SpatialTokens.CardRadius))
            .padding(16.dp),
        verticalArrangement = Arrangement.spacedBy(SpatialTokens.GapCozy),
    ) {
        FlowRow(
            horizontalArrangement = Arrangement.spacedBy(SpatialTokens.GapCozy),
            verticalArrangement = Arrangement.spacedBy(8.dp),
        ) {
            Button(
                onClick = { callbacks.onSetBatchQueueOpen(!open) },
                size = ButtonDefaults.Regular,
                modifier = Modifier
                    .spatialCompactHitTarget()
                    .semantics { stateDescription = expandedState },
                colors = ButtonDefaults.buttonColors(
                    containerColor = if (open) palette.accentFill else palette.controlFill,
                    contentColor = if (open) palette.onAccent else palette.primaryInk,
                ),
            ) {
                Text(
                    text = stringResource(R.string.spacepro_todo_batch_toggle, items.size),
                    style = spatialMetaStyle(),
                    color = if (open) palette.onAccent else palette.primaryInk,
                    maxLines = 1,
                )
            }
            if (stagedCount > 0) {
                SpatialGitPillButton(
                    label = stringResource(
                        if (todosState.submittingBatch) R.string.spacepro_todo_batch_submitting
                        else R.string.spacepro_todo_batch_submit,
                        stagedCount,
                    ),
                    onClick = callbacks.onSubmitBatch,
                    enabled = !todosState.submittingBatch,
                    tone = SpatialGitButtonTone.Primary,
                )
            }
        }

        if (!open) return

        Text(
            text = stringResource(R.string.spacepro_todo_batch_subtitle),
            style = spatialMetaStyle(),
            color = palette.secondaryInk,
        )

        items.forEach { item ->
            val draft = todosState.batchDraftsByRoundKey[item.roundKey]
            val result = todosState.batchResultsByRoundKey[item.roundKey]
            Column(
                modifier = Modifier
                    .fillMaxWidth()
                    .clip(RoundedCornerShape(SpatialTokens.ControlRadius))
                    .background(palette.cardSurface)
                    .border(1.dp, palette.subtleBorder, RoundedCornerShape(SpatialTokens.ControlRadius))
                    .padding(12.dp),
                verticalArrangement = Arrangement.spacedBy(8.dp),
            ) {
                Text(
                    text = item.title,
                    style = spatialBodyStyle().copy(fontWeight = FontWeight.SemiBold),
                    color = palette.primaryInk,
                    maxLines = 2,
                    overflow = TextOverflow.Ellipsis,
                )
                if (item.questionText.isNotBlank()) {
                    Text(
                        text = item.questionText,
                        style = spatialMetaStyle(),
                        color = palette.secondaryInk,
                    )
                }
                FlowRow(
                    horizontalArrangement = Arrangement.spacedBy(8.dp),
                    verticalArrangement = Arrangement.spacedBy(6.dp),
                ) {
                    item.options.forEach { opt ->
                        val selected = draft?.option == opt.label
                        SpatialGitPillButton(
                            label = opt.label,
                            onClick = {
                                callbacks.onStageBatchOption(
                                    item.roundKey,
                                    if (selected) null else opt.label,
                                )
                            },
                            enabled = !todosState.submittingBatch,
                            tone = if (selected) SpatialGitButtonTone.Primary else SpatialGitButtonTone.Neutral,
                            selected = selected,
                        )
                    }
                }
                SpatialKnowledgeTextInput(
                    value = draft?.reply.orEmpty(),
                    onValueChange = { callbacks.onStageBatchReply(item.roundKey, it) },
                    placeholder = stringResource(R.string.spacepro_todo_batch_reply_placeholder),
                    enabled = !todosState.submittingBatch,
                )
                if (result != null && !result.ok) {
                    Text(
                        text = result.error?.takeIf(String::isNotBlank)
                            ?: stringResource(R.string.spacepro_todo_batch_item_failed),
                        style = spatialMetaStyle(),
                        color = palette.dangerAccent,
                    )
                }
            }
        }
    }
}

@OptIn(ExperimentalLayoutApi::class)
@Composable
internal fun SpatialTodoManagePanel(
    todo: Todo,
    busy: Boolean,
    todosState: SpatialTodosWorkbenchState,
    zone: ZoneId,
    today: LocalDate,
    callbacks: TodosDeepCallbacks,
) {
    val palette = LocalSpatialPalette.current
    val presets = remember(today, zone) {
        SpatialTodosModel.duePresets(now = today.atStartOfDay(zone).toInstant(), zone = zone)
    }
    val currentPriority = SpatialTodosModel.normalizePriority(todo.priority)
    val currentDueDay = todo.dueDay ?: todo.dueBy(zone)?.atZone(zone)?.toLocalDate()
    val activeWatch = remember(todo) { SpatialTodosModel.activeWatch(todo) }
    val justFinished = remember(todo) { SpatialTodosModel.isJustFinished(todo) }

    var editing by rememberSaveable(todo.id) { mutableStateOf(false) }
    var draftTitle by rememberSaveable(todo.id) { mutableStateOf(todo.title) }
    var draftNotes by rememberSaveable(todo.id) { mutableStateOf(todo.notes) }
    var lastEditEpoch by remember(todo.id) { mutableStateOf(todosState.editSaveEpoch) }
    LaunchedEffect(todosState.editSaveEpoch) {
        if (todosState.editSaveEpoch > lastEditEpoch) {
            lastEditEpoch = todosState.editSaveEpoch
            editing = false
        }
    }

    var customDueOpen by rememberSaveable(todo.id) { mutableStateOf(false) }
    var customDueInput by rememberSaveable(todo.id) { mutableStateOf(currentDueDay?.toString().orEmpty()) }
    var customDueInvalid by rememberSaveable(todo.id) { mutableStateOf(false) }

    var confirmingStopWatch by remember(todo.id, activeWatch?.parkAt) { mutableStateOf(false) }
    var confirmingDelete by remember(todo.id) { mutableStateOf(false) }

    var decisionsOpen by rememberSaveable(todo.id) { mutableStateOf(false) }
    val decisionsEntry = todosState.decisionsByTodoId[todo.id]
    var addingDecision by rememberSaveable(todo.id) { mutableStateOf(false) }
    var revisingId by rememberSaveable(todo.id) { mutableStateOf("") }
    var decQuestion by rememberSaveable(todo.id) { mutableStateOf("") }
    var decChoice by rememberSaveable(todo.id) { mutableStateOf("") }
    var decReason by rememberSaveable(todo.id) { mutableStateOf("") }
    val decSaveEpoch = decisionsEntry?.saveEpoch ?: 0L
    var lastDecEpoch by remember(todo.id) { mutableStateOf(decSaveEpoch) }
    LaunchedEffect(decSaveEpoch) {
        if (decSaveEpoch > lastDecEpoch) {
            lastDecEpoch = decSaveEpoch
            addingDecision = false
            revisingId = ""
            decQuestion = ""
            decChoice = ""
            decReason = ""
        }
    }

    Column(
        modifier = Modifier
            .fillMaxWidth()
            .clip(RoundedCornerShape(SpatialTokens.ControlRadius))
            .background(palette.cardSurface)
            .border(1.dp, palette.subtleBorder, RoundedCornerShape(SpatialTokens.ControlRadius))
            .padding(12.dp),
        verticalArrangement = Arrangement.spacedBy(10.dp),
    ) {
        // 1. Priority selector (open to-dos).
        if (!todo.isDone) {
            Column(verticalArrangement = Arrangement.spacedBy(6.dp)) {
                Text(
                    text = stringResource(R.string.spacepro_todo_priority_heading),
                    style = spatialMetaStyle().copy(fontWeight = FontWeight.SemiBold),
                    color = palette.secondaryInk,
                )
                FlowRow(
                    horizontalArrangement = Arrangement.spacedBy(8.dp),
                    verticalArrangement = Arrangement.spacedBy(6.dp),
                ) {
                    val priorityOptions = listOf(
                        "high" to R.string.spacepro_todo_priority_high_opt,
                        "" to R.string.spacepro_todo_priority_normal_opt,
                        "low" to R.string.spacepro_todo_priority_low_opt,
                    )
                    priorityOptions.forEach { (wire, labelRes) ->
                        val selected = currentPriority == wire
                        SpatialGitPillButton(
                            label = stringResource(labelRes),
                            onClick = { if (!selected) callbacks.onSetPriority(todo.id, wire) },
                            enabled = !busy,
                            tone = if (selected) SpatialGitButtonTone.Primary else SpatialGitButtonTone.Neutral,
                            selected = selected,
                        )
                    }
                }
            }

            // 2. Due date presets + custom YYYY-MM-DD + Clear due.
            Column(verticalArrangement = Arrangement.spacedBy(6.dp)) {
                Text(
                    text = stringResource(R.string.spacepro_todo_due_heading),
                    style = spatialMetaStyle().copy(fontWeight = FontWeight.SemiBold),
                    color = palette.secondaryInk,
                )
                FlowRow(
                    horizontalArrangement = Arrangement.spacedBy(8.dp),
                    verticalArrangement = Arrangement.spacedBy(6.dp),
                ) {
                    SpatialGitPillButton(
                        label = stringResource(R.string.spacepro_todo_due_today),
                        onClick = {
                            customDueOpen = false
                            customDueInvalid = false
                            callbacks.onSetDueDay(todo.id, presets.today)
                        },
                        enabled = !busy,
                        tone = if (currentDueDay == presets.today) SpatialGitButtonTone.Primary else SpatialGitButtonTone.Neutral,
                        selected = currentDueDay == presets.today,
                    )
                    SpatialGitPillButton(
                        label = stringResource(R.string.spacepro_todo_due_tomorrow),
                        onClick = {
                            customDueOpen = false
                            customDueInvalid = false
                            callbacks.onSetDueDay(todo.id, presets.tomorrow)
                        },
                        enabled = !busy,
                        tone = if (currentDueDay == presets.tomorrow) SpatialGitButtonTone.Primary else SpatialGitButtonTone.Neutral,
                        selected = currentDueDay == presets.tomorrow,
                    )
                    SpatialGitPillButton(
                        label = stringResource(R.string.spacepro_todo_due_next_week),
                        onClick = {
                            customDueOpen = false
                            customDueInvalid = false
                            callbacks.onSetDueDay(todo.id, presets.nextWeek)
                        },
                        enabled = !busy,
                        tone = if (currentDueDay == presets.nextWeek) SpatialGitButtonTone.Primary else SpatialGitButtonTone.Neutral,
                        selected = currentDueDay == presets.nextWeek,
                    )
                    SpatialGitPillButton(
                        label = stringResource(R.string.spacepro_todo_due_custom),
                        onClick = {
                            customDueOpen = !customDueOpen
                            customDueInput = currentDueDay?.toString().orEmpty()
                            customDueInvalid = false
                        },
                        enabled = !busy,
                        tone = if (customDueOpen) SpatialGitButtonTone.Primary else SpatialGitButtonTone.Neutral,
                        selected = customDueOpen,
                    )
                    if (todo.due != null) {
                        SpatialGitPillButton(
                            label = stringResource(R.string.spacepro_todo_due_clear),
                            onClick = {
                                customDueOpen = false
                                customDueInvalid = false
                                callbacks.onClearDue(todo.id)
                            },
                            enabled = !busy,
                        )
                    }
                }
                if (customDueOpen) {
                    Row(
                        modifier = Modifier.fillMaxWidth(),
                        verticalAlignment = Alignment.CenterVertically,
                        horizontalArrangement = Arrangement.spacedBy(8.dp),
                    ) {
                        Box(modifier = Modifier.weight(1f)) {
                            SpatialKnowledgeTextInput(
                                value = customDueInput,
                                onValueChange = {
                                    customDueInput = it
                                    customDueInvalid = false
                                },
                                placeholder = stringResource(R.string.spacepro_todo_due_input_placeholder),
                                enabled = !busy,
                                monospace = true,
                            )
                        }
                        SpatialGitPillButton(
                            label = stringResource(R.string.spacepro_todo_due_apply),
                            onClick = {
                                val parsed = SpatialTodosModel.parseIsoDateStrict(customDueInput)
                                if (parsed == null) {
                                    customDueInvalid = true
                                } else {
                                    customDueInvalid = false
                                    customDueOpen = false
                                    callbacks.onSetDueDay(todo.id, parsed)
                                }
                            },
                            enabled = !busy && customDueInput.trim().isNotEmpty(),
                            tone = SpatialGitButtonTone.Primary,
                        )
                    }
                    if (customDueInvalid) {
                        Text(
                            text = stringResource(R.string.spacepro_todo_due_invalid),
                            style = spatialMetaStyle(),
                            color = palette.dangerAccent,
                        )
                    }
                }
            }
        }

        // 3. Parked Watch controls (`watch/check`, 2-step `watch/stop`).
        if (activeWatch != null) {
            Column(
                modifier = Modifier
                    .fillMaxWidth()
                    .clip(RoundedCornerShape(SpatialTokens.ControlRadius))
                    .background(palette.readingInset)
                    .border(1.dp, palette.subtleBorder, RoundedCornerShape(SpatialTokens.ControlRadius))
                    .padding(10.dp),
                verticalArrangement = Arrangement.spacedBy(6.dp),
            ) {
                Text(
                    text = stringResource(R.string.spacepro_todo_watch_title),
                    style = spatialMetaStyle().copy(fontWeight = FontWeight.SemiBold),
                    color = palette.accent,
                )
                val meta = listOfNotNull(
                    activeWatch.machine.takeIf(String::isNotBlank),
                    activeWatch.command.takeIf(String::isNotBlank),
                    stringResource(R.string.spacepro_todo_watch_interval_s, activeWatch.intervalS),
                ).joinToString(" · ")
                Text(text = meta, style = spatialMetaStyle(), color = palette.primaryInk)
                val obsSummary = listOfNotNull(
                    SpatialTodosModel.formatShortTimestamp(activeWatch.observation?.checkedAt)?.let {
                        stringResource(R.string.spacepro_todo_watch_last_check, it)
                    },
                    activeWatch.observation?.result?.summary?.takeIf(String::isNotBlank),
                    activeWatch.observation?.failure?.message?.takeIf(String::isNotBlank),
                ).joinToString(" · ")
                if (obsSummary.isNotEmpty()) {
                    Text(text = obsSummary, style = spatialMetaStyle(), color = palette.secondaryInk)
                }
                if (confirmingStopWatch) {
                    Row(horizontalArrangement = Arrangement.spacedBy(SpatialTokens.DestructiveGap)) {
                        SpatialGitPillButton(
                            label = stringResource(R.string.spacepro_cancel),
                            onClick = { confirmingStopWatch = false },
                            enabled = !busy,
                        )
                        SpatialGitPillButton(
                            label = stringResource(R.string.spacepro_todo_watch_stop_confirm),
                            onClick = {
                                confirmingStopWatch = false
                                callbacks.onStopWatch(todo.id, activeWatch.parkAt)
                            },
                            enabled = !busy,
                            tone = SpatialGitButtonTone.DangerSolid,
                        )
                    }
                } else {
                    FlowRow(
                        horizontalArrangement = Arrangement.spacedBy(SpatialTokens.GapCozy),
                        verticalArrangement = Arrangement.spacedBy(6.dp),
                    ) {
                        SpatialGitPillButton(
                            label = stringResource(R.string.spacepro_todo_watch_check_cta),
                            onClick = { callbacks.onCheckWatch(todo.id, activeWatch.parkAt) },
                            enabled = !busy,
                        )
                        SpatialGitPillButton(
                            label = stringResource(R.string.spacepro_todo_watch_stop_cta),
                            onClick = { confirmingStopWatch = true },
                            enabled = !busy,
                            tone = SpatialGitButtonTone.DangerSubtle,
                        )
                    }
                }
            }
        }

        // 4. Inline Edit Title & Notes.
        if (editing) {
            Column(verticalArrangement = Arrangement.spacedBy(8.dp)) {
                SpatialKnowledgeTextInput(
                    value = draftTitle,
                    onValueChange = { draftTitle = it },
                    placeholder = stringResource(R.string.spacepro_todo_edit_title_placeholder),
                    enabled = !busy,
                )
                SpatialKnowledgeTextInput(
                    value = draftNotes,
                    onValueChange = { draftNotes = it },
                    placeholder = stringResource(R.string.spacepro_todo_edit_notes_placeholder),
                    enabled = !busy,
                    multiline = true,
                )
                Row(horizontalArrangement = Arrangement.spacedBy(SpatialTokens.GapCozy)) {
                    SpatialGitPillButton(
                        label = stringResource(R.string.spacepro_cancel),
                        onClick = {
                            editing = false
                            draftTitle = todo.title
                            draftNotes = todo.notes
                        },
                        enabled = !busy,
                    )
                    SpatialGitPillButton(
                        label = stringResource(R.string.spacepro_todo_edit_save_cta),
                        onClick = { callbacks.onUpdateDetails(todo.id, draftTitle, draftNotes) },
                        enabled = !busy && draftTitle.trim().isNotEmpty(),
                        tone = SpatialGitButtonTone.Primary,
                    )
                }
            }
        }

        // 5. Action bar: Edit, Seen/Undo (Done items), Decisions log, Delete (2-step).
        val decisionsExpandedDesc = stringResource(
            if (decisionsOpen) R.string.spacepro_state_expanded else R.string.spacepro_state_collapsed,
        )
        if (confirmingDelete) {
            Column(
                modifier = Modifier
                    .fillMaxWidth()
                    .clip(RoundedCornerShape(SpatialTokens.ControlRadius))
                    .background(palette.dangerContainer)
                    .border(1.dp, palette.dangerAccent.copy(alpha = 0.5f), RoundedCornerShape(SpatialTokens.ControlRadius))
                    .padding(12.dp),
                verticalArrangement = Arrangement.spacedBy(8.dp),
            ) {
                Text(
                    text = stringResource(R.string.spacepro_todo_delete_confirm_body),
                    style = spatialMetaStyle(),
                    color = palette.dangerAccent,
                )
                Row(horizontalArrangement = Arrangement.spacedBy(SpatialTokens.DestructiveGap)) {
                    SpatialGitPillButton(
                        label = stringResource(R.string.spacepro_cancel),
                        onClick = { confirmingDelete = false },
                        enabled = !busy,
                    )
                    SpatialGitPillButton(
                        label = stringResource(R.string.spacepro_todo_delete_confirm_cta),
                        onClick = {
                            confirmingDelete = false
                            callbacks.onDeleteTodo(todo.id)
                        },
                        enabled = !busy,
                        tone = SpatialGitButtonTone.DangerSolid,
                    )
                }
            }
        } else {
            FlowRow(
                horizontalArrangement = Arrangement.spacedBy(SpatialTokens.GapCozy),
                verticalArrangement = Arrangement.spacedBy(6.dp),
            ) {
                if (!editing) {
                    SpatialGitPillButton(
                        label = stringResource(R.string.spacepro_todo_edit_cta),
                        onClick = {
                            draftTitle = todo.title
                            draftNotes = todo.notes
                            editing = true
                        },
                        enabled = !busy,
                    )
                }
                if (todo.isDone && !todo.isCancelled) {
                    SpatialGitPillButton(
                        label = stringResource(
                            if (justFinished) R.string.spacepro_todo_seen_got_it
                            else R.string.spacepro_todo_seen_undo,
                        ),
                        onClick = { callbacks.onSetSeen(todo.id, justFinished) },
                        enabled = !busy,
                        tone = if (justFinished) SpatialGitButtonTone.Primary else SpatialGitButtonTone.Neutral,
                    )
                }
                if (decisionsEntry?.supported != false) {
                    val count = decisionsEntry?.items?.size
                    val decLabel = if (count != null) {
                        stringResource(R.string.spacepro_todo_decisions_toggle_count, count)
                    } else {
                        stringResource(R.string.spacepro_todo_decisions_toggle)
                    }
                    SpatialGitPillButton(
                        label = decLabel,
                        onClick = {
                            val next = !decisionsOpen
                            decisionsOpen = next
                            if (next) callbacks.onLoadDecisions(todo.id, false)
                        },
                        modifier = Modifier.semantics { stateDescription = decisionsExpandedDesc },
                        tone = if (decisionsOpen) SpatialGitButtonTone.Primary else SpatialGitButtonTone.Neutral,
                        selected = decisionsOpen,
                    )
                }
                SpatialGitPillButton(
                    label = stringResource(R.string.spacepro_todo_delete_cta),
                    onClick = { confirmingDelete = true },
                    enabled = !busy,
                    tone = SpatialGitButtonTone.DangerSubtle,
                )
            }
        }

        // 6. Collapsible Decision Log & Manual Recording / Revision.
        if (decisionsOpen && decisionsEntry?.supported != false) {
            Column(
                modifier = Modifier
                    .fillMaxWidth()
                    .clip(RoundedCornerShape(SpatialTokens.ControlRadius))
                    .background(palette.readingInset)
                    .border(1.dp, palette.subtleBorder, RoundedCornerShape(SpatialTokens.ControlRadius))
                    .padding(12.dp),
                verticalArrangement = Arrangement.spacedBy(8.dp),
            ) {
                FlowRow(
                    horizontalArrangement = Arrangement.spacedBy(SpatialTokens.GapCozy),
                    verticalArrangement = Arrangement.spacedBy(6.dp),
                ) {
                    Text(
                        text = stringResource(R.string.spacepro_todo_decisions_heading),
                        style = spatialMetaStyle().copy(fontWeight = FontWeight.SemiBold),
                        color = palette.accent,
                    )
                    if (!addingDecision) {
                        SpatialGitPillButton(
                            label = stringResource(R.string.spacepro_todo_decision_add_cta),
                            onClick = {
                                addingDecision = true
                                revisingId = ""
                                decQuestion = ""
                                decChoice = ""
                                decReason = ""
                            },
                            enabled = decisionsEntry?.adding != true && decisionsEntry?.loading != true,
                        )
                    }
                }

                if (decisionsEntry?.loading == true) {
                    Text(
                        text = stringResource(R.string.spacepro_todo_decisions_loading),
                        style = spatialMetaStyle(),
                        color = palette.secondaryInk,
                    )
                } else if (!decisionsEntry?.error.isNullOrBlank()) {
                    Text(
                        text = decisionsEntry.error,
                        style = spatialMetaStyle(),
                        color = palette.dangerAccent,
                    )
                    SpatialGitPillButton(
                        label = stringResource(R.string.spacepro_retry),
                        onClick = { callbacks.onLoadDecisions(todo.id, true) },
                    )
                } else if (decisionsEntry?.items.isNullOrEmpty()) {
                    Text(
                        text = stringResource(R.string.spacepro_todo_decisions_empty),
                        style = spatialMetaStyle(),
                        color = palette.tertiaryInk,
                    )
                } else {
                    decisionsEntry.items.forEach { dec ->
                        Column(
                            modifier = Modifier
                                .fillMaxWidth()
                                .clip(RoundedCornerShape(SpatialTokens.ControlRadius))
                                .background(palette.cardSurface)
                                .border(1.dp, palette.subtleBorder, RoundedCornerShape(SpatialTokens.ControlRadius))
                                .padding(10.dp),
                            verticalArrangement = Arrangement.spacedBy(4.dp),
                        ) {
                            Text(
                                text = dec.question.ifBlank { stringResource(R.string.spacepro_todo_decision_untitled) },
                                style = spatialMetaStyle().copy(
                                    fontWeight = FontWeight.SemiBold,
                                    textDecoration = if (!dec.isCurrent) TextDecoration.LineThrough else TextDecoration.None,
                                ),
                                color = if (dec.isCurrent) palette.primaryInk else palette.tertiaryInk,
                            )
                            Text(
                                text = dec.choice,
                                style = spatialBodyStyle(),
                                color = if (dec.isCurrent) palette.accent else palette.secondaryInk,
                            )
                            if (dec.reason.isNotBlank()) {
                                Text(
                                    text = dec.reason,
                                    style = spatialMetaStyle(),
                                    color = palette.secondaryInk,
                                )
                            }
                            FlowRow(
                                horizontalArrangement = Arrangement.spacedBy(8.dp),
                                verticalArrangement = Arrangement.spacedBy(4.dp),
                            ) {
                                if (!dec.isCurrent) {
                                    WorkbenchTag(
                                        label = stringResource(R.string.spacepro_todo_decision_superseded_tag),
                                        accent = palette.tertiaryInk,
                                    )
                                }
                                SpatialTodosModel.formatShortTimestamp(dec.createdAt)?.let { ts ->
                                    WorkbenchTag(label = ts, accent = palette.secondaryInk)
                                }
                                if (dec.isCurrent && !addingDecision) {
                                    SpatialGitPillButton(
                                        label = stringResource(R.string.spacepro_todo_decision_revise_cta),
                                        onClick = {
                                            addingDecision = true
                                            revisingId = dec.id
                                            decQuestion = dec.question
                                            decChoice = ""
                                            decReason = ""
                                        },
                                        enabled = decisionsEntry.adding != true && !decisionsEntry.loading,
                                    )
                                }
                            }
                        }
                    }
                }

                if (addingDecision) {
                    val busyAdding = decisionsEntry?.adding == true || decisionsEntry?.loading == true
                    Column(verticalArrangement = Arrangement.spacedBy(8.dp)) {
                        if (revisingId.isNotEmpty()) {
                            Text(
                                text = stringResource(R.string.spacepro_todo_decision_revising_note),
                                style = spatialMetaStyle(),
                                color = palette.workingText,
                            )
                        }
                        SpatialKnowledgeTextInput(
                            value = decQuestion,
                            onValueChange = { decQuestion = it },
                            placeholder = stringResource(R.string.spacepro_todo_decision_question_placeholder),
                            enabled = !busyAdding,
                        )
                        SpatialKnowledgeTextInput(
                            value = decChoice,
                            onValueChange = { decChoice = it },
                            placeholder = stringResource(R.string.spacepro_todo_decision_choice_placeholder),
                            enabled = !busyAdding,
                        )
                        SpatialKnowledgeTextInput(
                            value = decReason,
                            onValueChange = { decReason = it },
                            placeholder = stringResource(R.string.spacepro_todo_decision_reason_placeholder),
                            enabled = !busyAdding,
                        )
                        Row(horizontalArrangement = Arrangement.spacedBy(SpatialTokens.GapCozy)) {
                            SpatialGitPillButton(
                                label = stringResource(R.string.spacepro_cancel),
                                onClick = {
                                    addingDecision = false
                                    revisingId = ""
                                    decQuestion = ""
                                    decChoice = ""
                                    decReason = ""
                                },
                                enabled = !busyAdding,
                            )
                            SpatialGitPillButton(
                                label = stringResource(R.string.spacepro_todo_decision_save_cta),
                                onClick = {
                                    callbacks.onAddDecision(todo.id, decQuestion, decChoice, decReason, revisingId)
                                },
                                enabled = !busyAdding && decQuestion.trim().isNotEmpty() && decChoice.trim().isNotEmpty(),
                                tone = SpatialGitButtonTone.Primary,
                            )
                        }
                    }
                }
            }
        }
    }
}

@Composable
internal fun SpatialTodoHistoryFooter(
    hasMore: Boolean,
    loading: Boolean,
    error: String?,
    onLoadMore: () -> Unit,
) {
    if (!hasMore && error.isNullOrBlank()) return
    val palette = LocalSpatialPalette.current
    Column(
        modifier = Modifier
            .fillMaxWidth()
            .readingSurface(fill = palette.readingInset)
            .border(1.dp, palette.subtleBorder, RoundedCornerShape(SpatialTokens.CardRadius))
            .padding(14.dp),
        verticalArrangement = Arrangement.spacedBy(8.dp),
    ) {
        if (!error.isNullOrBlank()) {
            Text(text = error, style = spatialMetaStyle(), color = palette.dangerAccent)
        }
        if (hasMore) {
            SpatialGitPillButton(
                label = stringResource(
                    if (loading) R.string.spacepro_todo_history_loading
                    else R.string.spacepro_todo_history_load_more,
                ),
                onClick = onLoadMore,
                enabled = !loading,
            )
        }
    }
}
