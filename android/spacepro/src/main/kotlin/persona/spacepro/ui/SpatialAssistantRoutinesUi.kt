package persona.spacepro.ui

import androidx.compose.foundation.background
import androidx.compose.foundation.border
import androidx.compose.foundation.clickable
import androidx.compose.foundation.horizontalScroll
import androidx.compose.foundation.layout.Arrangement
import androidx.compose.foundation.layout.Box
import androidx.compose.foundation.layout.Column
import androidx.compose.foundation.layout.ExperimentalLayoutApi
import androidx.compose.foundation.layout.FlowRow
import androidx.compose.foundation.layout.Row
import androidx.compose.foundation.layout.Spacer
import androidx.compose.foundation.layout.defaultMinSize
import androidx.compose.foundation.layout.fillMaxWidth
import androidx.compose.foundation.layout.padding
import androidx.compose.foundation.layout.width
import androidx.compose.foundation.rememberScrollState
import androidx.compose.foundation.shape.RoundedCornerShape
import androidx.compose.foundation.text.BasicTextField
import androidx.compose.runtime.Composable
import androidx.compose.runtime.Immutable
import androidx.compose.runtime.LaunchedEffect
import androidx.compose.runtime.getValue
import androidx.compose.runtime.mutableStateOf
import androidx.compose.runtime.remember
import androidx.compose.runtime.setValue
import androidx.compose.ui.Alignment
import androidx.compose.ui.Modifier
import androidx.compose.ui.draw.clip
import androidx.compose.ui.graphics.Color
import androidx.compose.ui.graphics.SolidColor
import androidx.compose.ui.res.stringResource
import androidx.compose.ui.semantics.Role
import androidx.compose.ui.semantics.selected
import androidx.compose.ui.semantics.semantics
import androidx.compose.ui.semantics.stateDescription
import androidx.compose.ui.text.font.FontWeight
import androidx.compose.ui.text.style.TextOverflow
import androidx.compose.ui.unit.dp
import com.pico.spatial.ui.design.PicoTheme
import com.pico.spatial.ui.design.Text
import persona.core.contracts.ExternalWatch
import persona.core.contracts.ExternalWatchAction
import persona.core.contracts.ExternalWatchStatus
import persona.core.contracts.SessionKey
import persona.core.contracts.api.Run
import persona.core.contracts.api.ScheduleTags
import persona.core.contracts.api.ScheduledRunPhase
import persona.core.contracts.api.ScheduledTask
import persona.spacepro.R
import persona.spacepro.state.SpatialAssistantRoutinesErrorKind
import persona.spacepro.state.SpatialAssistantRoutinesModel
import persona.spacepro.state.SpatialAssistantRoutinesNoticeKind
import persona.spacepro.state.SpatialAssistantRoutinesState
import persona.spacepro.state.SpatialAssistantRoutinesTab
import persona.spacepro.state.SpatialCronPreviewState
import persona.spacepro.state.SpatialRoutineDraft
import persona.spacepro.state.SpatialUiState
import persona.spacepro.state.SpatialWatchFilter
import persona.spacepro.state.WorkspaceMode

@Immutable
data class AssistantRoutinesActions(
    val onRefresh: (expectedHubGen: Long) -> Unit = {},
    val onSelectTagFilter: (tag: String?, expectedHubGen: Long) -> Unit = { _, _ -> },
    val onDismissFeedback: (expectedHubGen: Long) -> Unit = {},
    val onPreviewCron: (expression: String, expectedHubGen: Long) -> Unit = { _, _ -> },
    val onClearCronPreview: (expectedHubGen: Long) -> Unit = {},
    val onSaveRoutine: (existingTaskId: String?, draft: SpatialRoutineDraft, expectedHubGen: Long) -> Unit = { _, _, _ -> },
    val onToggleTaskEnabled: (taskId: String, enabled: Boolean, expectedHubGen: Long) -> Unit = { _, _, _ -> },
    val onDeleteTask: (taskId: String, expectedHubGen: Long) -> Unit = { _, _ -> },
    val onRunTaskNow: (taskId: String, expectedHubGen: Long) -> Unit = { _, _ -> },
    val onFreshNextRun: (taskId: String, expectedHubGen: Long) -> Unit = { _, _ -> },
    val onSkipNextRun: (taskId: String, at: String, expectedHubGen: Long) -> Unit = { _, _, _ -> },
    val onClearSkipNextRun: (taskId: String, at: String, token: String, expectedHubGen: Long) -> Unit = { _, _, _, _ -> },
    val onRevokeStartGrant: (taskId: String, kind: String?, expectedHubGen: Long) -> Unit = { _, _, _ -> },
    val onOpenRunSession: (sessionKey: SessionKey, expectedHubGen: Long) -> Unit = { _, _ -> },
    val onPauseWatch: (watchId: String, expectedHubGen: Long) -> Unit = { _, _ -> },
    val onResumeWatch: (watchId: String, expectedHubGen: Long) -> Unit = { _, _ -> },
    val onDeleteWatch: (watchId: String, expectedHubGen: Long) -> Unit = { _, _ -> },
)

private enum class RoutinePillTone {
    Primary,
    Neutral,
    Selected,
    DangerSubtle,
    DangerSolid,
}

@Composable
private fun RoutinesActionPill(
    label: String,
    onClick: () -> Unit,
    modifier: Modifier = Modifier,
    enabled: Boolean = true,
    tone: RoutinePillTone = RoutinePillTone.Neutral,
    isSelected: Boolean? = null,
    compact: Boolean = false,
) {
    val palette = LocalSpatialPalette.current
    val selectedDesc = stringResource(R.string.spacepro_state_selected)
    val containerColor = if (!enabled) {
        palette.readingInset
    } else {
        when (tone) {
            RoutinePillTone.Primary -> palette.accentFill
            RoutinePillTone.Neutral -> palette.controlFill
            RoutinePillTone.Selected -> palette.selectedSurface
            RoutinePillTone.DangerSubtle -> palette.dangerContainer
            RoutinePillTone.DangerSolid -> palette.dangerAccent
        }
    }
    val borderColor = if (!enabled) {
        palette.subtleBorder
    } else {
        when (tone) {
            RoutinePillTone.Primary -> palette.accent
            RoutinePillTone.Neutral -> palette.subtleBorder
            RoutinePillTone.Selected -> palette.accent
            RoutinePillTone.DangerSubtle -> palette.dangerAccent.copy(alpha = if (palette.isDark) 0.55f else 0.35f)
            RoutinePillTone.DangerSolid -> palette.dangerAccent
        }
    }
    val contentColor = if (!enabled) {
        palette.secondaryInk
    } else {
        when (tone) {
            RoutinePillTone.Primary -> palette.onAccent
            RoutinePillTone.Neutral -> palette.primaryInk
            RoutinePillTone.Selected -> palette.strongAccentInk
            RoutinePillTone.DangerSubtle -> if (palette.isDark) Color(0xFFFFB4AE) else palette.dangerAccent
            RoutinePillTone.DangerSolid -> palette.onDangerAccent
        }
    }
    val minHeight = if (compact) SpatialTokens.CompactHitMin else SpatialTokens.HitMin
    val selMod = if (isSelected != null) {
        Modifier.semantics {
            selected = isSelected
            if (isSelected) stateDescription = selectedDesc
        }
    } else {
        Modifier
    }
    Box(
        modifier = modifier
            .defaultMinSize(minHeight = minHeight)
            .clip(RoundedCornerShape(SpatialTokens.PillRadius))
            .background(containerColor)
            .border(1.dp, borderColor, RoundedCornerShape(SpatialTokens.PillRadius))
            .spatialAdaptiveHover(SpatialTokens.PillRadius)
            .then(selMod)
            .clickable(enabled = enabled, role = Role.Button, onClick = onClick)
            .padding(horizontal = if (compact) 14.dp else 16.dp, vertical = if (compact) 8.dp else 10.dp),
        contentAlignment = Alignment.Center,
    ) {
        Text(
            text = label,
            style = spatialMetaStyle().copy(
                fontWeight = if (tone == RoutinePillTone.Primary || tone == RoutinePillTone.Selected) {
                    FontWeight.SemiBold
                } else {
                    FontWeight.Medium
                },
            ),
            color = contentColor,
            maxLines = 1,
            overflow = TextOverflow.Ellipsis,
        )
    }
}

@Composable
private fun RoutinesBadgePill(
    text: String,
    containerColor: Color,
    contentColor: Color,
) {
    Text(
        text = text,
        style = spatialMetaStyle().copy(fontWeight = FontWeight.SemiBold),
        color = contentColor,
        maxLines = 1,
        overflow = TextOverflow.Ellipsis,
        modifier = Modifier
            .clip(RoundedCornerShape(SpatialTokens.PillRadius))
            .background(containerColor)
            .padding(horizontal = 10.dp, vertical = 4.dp),
    )
}

@Composable
private fun RoutinesInlineTextField(
    value: String,
    onValueChange: (String) -> Unit,
    placeholder: String,
    enabled: Boolean = true,
    singleLine: Boolean = true,
    minLines: Int = 1,
    modifier: Modifier = Modifier,
) {
    val palette = LocalSpatialPalette.current
    Box(
        modifier = modifier
            .fillMaxWidth()
            .defaultMinSize(minHeight = if (singleLine) SpatialTokens.CompactHitMin else 84.dp)
            .clip(RoundedCornerShape(SpatialTokens.ControlRadius))
            .background(palette.readingInset)
            .border(1.dp, palette.subtleBorder, RoundedCornerShape(SpatialTokens.ControlRadius))
            .padding(horizontal = 14.dp, vertical = 10.dp),
        contentAlignment = if (singleLine) Alignment.CenterStart else Alignment.TopStart,
    ) {
        if (value.isEmpty()) {
            Text(
                text = placeholder,
                style = spatialBodyStyle(),
                color = PicoTheme.colorScheme.labelTertiary,
                maxLines = if (singleLine) 1 else 3,
                overflow = TextOverflow.Ellipsis,
            )
        }
        BasicTextField(
            value = value,
            onValueChange = onValueChange,
            enabled = enabled,
            singleLine = singleLine,
            minLines = minLines,
            textStyle = spatialBodyStyle().copy(color = PicoTheme.colorScheme.labelPrimary),
            cursorBrush = SolidColor(palette.accent),
            modifier = Modifier.fillMaxWidth(),
        )
    }
}

@Composable
private fun RoutinesDestructiveConfirmRow(
    prompt: String,
    confirmLabel: String,
    busy: Boolean,
    onConfirm: () -> Unit,
    onCancel: () -> Unit,
) {
    val palette = LocalSpatialPalette.current
    Column(
        modifier = Modifier
            .fillMaxWidth()
            .clip(RoundedCornerShape(SpatialTokens.ControlRadius))
            .background(palette.dangerContainer)
            .border(1.dp, palette.dangerAccent.copy(alpha = 0.45f), RoundedCornerShape(SpatialTokens.ControlRadius))
            .padding(horizontal = 14.dp, vertical = 10.dp),
        verticalArrangement = Arrangement.spacedBy(8.dp),
    ) {
        Text(
            text = prompt,
            style = spatialMetaStyle().copy(fontWeight = FontWeight.SemiBold),
            color = if (palette.isDark) Color(0xFFFFB4AE) else palette.dangerAccent,
        )
        Row(
            horizontalArrangement = Arrangement.spacedBy(SpatialTokens.DestructiveGap),
            verticalAlignment = Alignment.CenterVertically,
        ) {
            RoutinesActionPill(
                label = stringResource(R.string.spacepro_cancel),
                onClick = onCancel,
                enabled = !busy,
                tone = RoutinePillTone.Neutral,
                compact = true,
            )
            RoutinesActionPill(
                label = confirmLabel,
                onClick = onConfirm,
                enabled = !busy,
                tone = RoutinePillTone.DangerSolid,
                compact = true,
            )
        }
    }
}

@Composable
internal fun SpatialAssistantRoutinesSection(
    state: SpatialUiState,
    actions: AssistantRoutinesActions,
    modifier: Modifier = Modifier,
) {
    val hubGen = state.machineTelemetry.hubGeneration
    val routinesState = state.assistantRoutines
    val isDemo = state.workspaceMode == WorkspaceMode.Demo
    val cronEnabled = isDemo || ScheduledTask.CRON_FEATURE in state.hubFeatures
    var expanded by remember(hubGen) { mutableStateOf(false) }
    var activeTab by remember(hubGen) { mutableStateOf(SpatialAssistantRoutinesTab.Routines) }
    // Hoisted above `when (activeTab)` so switching to Runs/Watches never discards an in-progress routine draft (P2-1).
    var draftManager by remember(hubGen) { mutableStateOf(routinesState.loadedManager) }
    var editingTaskId by remember(hubGen) { mutableStateOf<String?>(null) }
    var editDraft by remember(hubGen) { mutableStateOf(SpatialRoutineDraft()) }
    var createExpanded by remember(hubGen) { mutableStateOf(false) }
    var createDraft by remember(hubGen) { mutableStateOf(SpatialRoutineDraft()) }
    var confirmingDeleteTaskId by remember(hubGen) { mutableStateOf<String?>(null) }
    var confirmingRevokeGrantTaskId by remember(hubGen) { mutableStateOf<String?>(null) }
    val activeManager = SpatialAssistantRoutinesModel.normalizeManager(state.activeAssistantSession?.manager)

    val hasDirtyRoutineDraft = editingTaskId != null ||
        createDraft != SpatialRoutineDraft()
    val routineManagerMismatched = draftManager != routinesState.loadedManager

    LaunchedEffect(routinesState.loadedManager, hasDirtyRoutineDraft) {
        if (routinesState.loadedManager != draftManager && !hasDirtyRoutineDraft) {
            draftManager = routinesState.loadedManager
            confirmingDeleteTaskId = null
            confirmingRevokeGrantTaskId = null
        }
    }

    LaunchedEffect(routinesState.feedbackNonce, routinesState.feedbackKind) {
        when (routinesState.feedbackKind) {
            SpatialAssistantRoutinesNoticeKind.TaskCreated -> {
                createDraft = SpatialRoutineDraft()
                createExpanded = false
                actions.onClearCronPreview(hubGen)
            }
            SpatialAssistantRoutinesNoticeKind.TaskUpdated -> {
                editingTaskId = null
                actions.onClearCronPreview(hubGen)
            }
            else -> Unit
        }
    }

    LaunchedEffect(routinesState.tasks, routineManagerMismatched) {
        if (!routineManagerMismatched) {
            val ids = routinesState.tasks.mapTo(HashSet()) { it.id }
            if (editingTaskId != null && editingTaskId !in ids) editingTaskId = null
            if (confirmingDeleteTaskId != null && confirmingDeleteTaskId !in ids) confirmingDeleteTaskId = null
            if (confirmingRevokeGrantTaskId != null && confirmingRevokeGrantTaskId !in ids) confirmingRevokeGrantTaskId = null
        }
    }

    LaunchedEffect(expanded, hubGen, activeManager) {
        if (expanded && (!routinesState.loaded || routinesState.loadedManager != activeManager)) {
            actions.onRefresh(hubGen)
        }
    }

    val enabledTasksCount = remember(routinesState.tasks) { routinesState.tasks.count { it.enabled } }
    val activeWatchCount = routinesState.watchCounts.active
    val summary = when {
        routinesState.loading && !routinesState.loaded -> stringResource(R.string.spacepro_routines_loading)
        !routinesState.loaded -> stringResource(R.string.spacepro_routines_summary_tap)
        else -> stringResource(
            R.string.spacepro_routines_summary_counts,
            enabledTasksCount,
            routinesState.tasks.size,
            activeWatchCount,
        )
    }

    CollapsibleSettingsBlock(
        title = stringResource(R.string.spacepro_routines_section_title),
        summary = summary,
        expanded = expanded,
        onToggle = { expanded = !expanded },
    ) {
        Column(
            modifier = modifier.fillMaxWidth(),
            verticalArrangement = Arrangement.spacedBy(SpatialTokens.GapMin),
        ) {
            val controlsBusy = routinesState.busy || routinesState.loading
            Row(
                modifier = Modifier.fillMaxWidth(),
                verticalAlignment = Alignment.CenterVertically,
                horizontalArrangement = Arrangement.spacedBy(SpatialTokens.GapCozy),
            ) {
                Row(
                    modifier = Modifier
                        .weight(1f)
                        .horizontalScroll(rememberScrollState()),
                    horizontalArrangement = Arrangement.spacedBy(SpatialTokens.GapCozy),
                ) {
                    SpatialAssistantRoutinesTab.entries.forEach { tab ->
                        val selected = activeTab == tab
                        val label = when (tab) {
                            SpatialAssistantRoutinesTab.Routines -> stringResource(
                                R.string.spacepro_routines_tab_tasks,
                                routinesState.tasks.size,
                            )
                            SpatialAssistantRoutinesTab.Runs -> stringResource(
                                R.string.spacepro_routines_tab_runs,
                                routinesState.runs.size,
                            )
                            SpatialAssistantRoutinesTab.Watches -> stringResource(
                                R.string.spacepro_routines_tab_watches,
                                routinesState.watchCounts.total,
                            )
                        }
                        RoutinesActionPill(
                            label = label,
                            onClick = { activeTab = tab },
                            tone = if (selected) RoutinePillTone.Primary else RoutinePillTone.Neutral,
                            isSelected = selected,
                            compact = true,
                        )
                    }
                }
                RoutinesActionPill(
                    label = stringResource(R.string.spacepro_workbench_refresh),
                    onClick = { actions.onRefresh(hubGen) },
                    enabled = !controlsBusy,
                    tone = RoutinePillTone.Neutral,
                    compact = true,
                )
            }

            if (routinesState.feedbackKind != null || routinesState.feedbackErrorKind != null) {
                RoutinesFeedbackBanner(
                    notice = routinesState.feedbackKind,
                    error = routinesState.feedbackErrorKind,
                    detail = routinesState.feedbackDetail,
                    onDismiss = { actions.onDismissFeedback(hubGen) },
                )
            }

            if (routinesState.loading && !routinesState.loaded) {
                Text(
                    text = stringResource(R.string.spacepro_routines_loading),
                    style = spatialMetaStyle(),
                    color = PicoTheme.colorScheme.labelSecondary,
                )
                return@Column
            }

            when (activeTab) {
                SpatialAssistantRoutinesTab.Routines -> RoutinesTabBody(
                    hubGen = hubGen,
                    routinesState = routinesState,
                    cronEnabled = cronEnabled,
                    controlsBusy = controlsBusy,
                    managerMismatched = routineManagerMismatched,
                    editingTaskId = editingTaskId,
                    editDraft = editDraft,
                    createExpanded = createExpanded,
                    createDraft = createDraft,
                    confirmingDeleteTaskId = confirmingDeleteTaskId,
                    confirmingRevokeGrantTaskId = confirmingRevokeGrantTaskId,
                    onDiscardManagerDraft = {
                        draftManager = routinesState.loadedManager
                        editingTaskId = null
                        createExpanded = false
                        createDraft = SpatialRoutineDraft()
                        confirmingDeleteTaskId = null
                        confirmingRevokeGrantTaskId = null
                        actions.onClearCronPreview(hubGen)
                    },
                    onEditingTaskIdChange = { editingTaskId = it },
                    onEditDraftChange = { editDraft = it },
                    onCreateExpandedChange = { createExpanded = it },
                    onCreateDraftChange = { createDraft = it },
                    onConfirmingDeleteTaskIdChange = { confirmingDeleteTaskId = it },
                    onConfirmingRevokeGrantTaskIdChange = { confirmingRevokeGrantTaskId = it },
                    actions = actions,
                )
                SpatialAssistantRoutinesTab.Runs -> RunsTabBody(
                    hubGen = hubGen,
                    routinesState = routinesState,
                    controlsBusy = controlsBusy,
                    actions = actions,
                )
                SpatialAssistantRoutinesTab.Watches -> WatchesTabBody(
                    hubGen = hubGen,
                    routinesState = routinesState,
                    controlsBusy = controlsBusy,
                    actions = actions,
                )
            }
        }
    }
}

@Composable
private fun RoutinesFeedbackBanner(
    notice: SpatialAssistantRoutinesNoticeKind?,
    error: SpatialAssistantRoutinesErrorKind?,
    detail: String?,
    onDismiss: () -> Unit,
) {
    val palette = LocalSpatialPalette.current
    val isError = error != null
    val headline = when {
        error != null -> when (error) {
            SpatialAssistantRoutinesErrorKind.InvalidTitle -> stringResource(R.string.spacepro_routines_err_title)
            SpatialAssistantRoutinesErrorKind.InvalidPrompt -> stringResource(R.string.spacepro_routines_err_prompt)
            SpatialAssistantRoutinesErrorKind.InvalidSchedule -> stringResource(R.string.spacepro_routines_err_schedule)
            SpatialAssistantRoutinesErrorKind.InvalidTags -> stringResource(R.string.spacepro_routines_err_tags)
            SpatialAssistantRoutinesErrorKind.StateNoteTooLong -> stringResource(R.string.spacepro_routines_err_state_too_long)
            SpatialAssistantRoutinesErrorKind.SkipUnsupported -> stringResource(R.string.spacepro_routines_err_skip_unsupported)
            SpatialAssistantRoutinesErrorKind.SkipConflict -> stringResource(R.string.spacepro_routines_err_skip_conflict)
            SpatialAssistantRoutinesErrorKind.WatchesUnsupported -> stringResource(R.string.spacepro_routines_err_watches_unsupported)
            SpatialAssistantRoutinesErrorKind.WatchesForbidden -> stringResource(R.string.spacepro_routines_err_watches_forbidden)
            SpatialAssistantRoutinesErrorKind.WatchAlreadyCompleted -> stringResource(R.string.spacepro_routines_err_watch_completed)
            SpatialAssistantRoutinesErrorKind.WatchNotFound -> stringResource(R.string.spacepro_routines_err_watch_not_found)
            SpatialAssistantRoutinesErrorKind.NotFound -> stringResource(R.string.spacepro_routines_err_not_found)
            SpatialAssistantRoutinesErrorKind.Forbidden -> stringResource(R.string.spacepro_routines_err_forbidden)
            SpatialAssistantRoutinesErrorKind.Refused -> stringResource(R.string.spacepro_routines_err_refused)
            SpatialAssistantRoutinesErrorKind.Unsupported -> stringResource(R.string.spacepro_routines_err_unsupported)
            SpatialAssistantRoutinesErrorKind.Failed -> stringResource(R.string.spacepro_routines_err_failed)
        }
        notice != null -> when (notice) {
            SpatialAssistantRoutinesNoticeKind.TaskCreated -> stringResource(R.string.spacepro_routines_notice_created)
            SpatialAssistantRoutinesNoticeKind.TaskUpdated -> stringResource(R.string.spacepro_routines_notice_updated)
            SpatialAssistantRoutinesNoticeKind.TaskToggled -> stringResource(R.string.spacepro_routines_notice_toggled)
            SpatialAssistantRoutinesNoticeKind.TaskDeleted -> stringResource(R.string.spacepro_routines_notice_deleted)
            SpatialAssistantRoutinesNoticeKind.TaskRunStarted -> stringResource(R.string.spacepro_routines_notice_run_started)
            SpatialAssistantRoutinesNoticeKind.TaskFreshArmed -> stringResource(R.string.spacepro_routines_notice_fresh_armed)
            SpatialAssistantRoutinesNoticeKind.TaskSkipNextSet -> stringResource(R.string.spacepro_routines_notice_skip_set)
            SpatialAssistantRoutinesNoticeKind.TaskSkipNextCleared -> stringResource(R.string.spacepro_routines_notice_skip_cleared)
            SpatialAssistantRoutinesNoticeKind.TaskStartGrantRevoked -> stringResource(R.string.spacepro_routines_notice_grant_revoked)
            SpatialAssistantRoutinesNoticeKind.WatchPaused -> stringResource(R.string.spacepro_routines_notice_watch_paused)
            SpatialAssistantRoutinesNoticeKind.WatchResumed -> stringResource(R.string.spacepro_routines_notice_watch_resumed)
            SpatialAssistantRoutinesNoticeKind.WatchDeleted -> stringResource(R.string.spacepro_routines_notice_watch_deleted)
        }
        else -> return
    }
    val fill = if (isError) palette.dangerContainer else palette.controlFill
    val borderColor = if (isError) palette.dangerAccent.copy(alpha = 0.45f) else palette.subtleBorder
    val titleColor = if (isError) {
        if (palette.isDark) Color(0xFFFFB4AE) else palette.dangerAccent
    } else {
        palette.positiveText
    }
    Row(
        modifier = Modifier
            .fillMaxWidth()
            .clip(RoundedCornerShape(SpatialTokens.ControlRadius))
            .background(fill)
            .border(1.dp, borderColor, RoundedCornerShape(SpatialTokens.ControlRadius))
            .padding(horizontal = 14.dp, vertical = 10.dp),
        verticalAlignment = Alignment.CenterVertically,
        horizontalArrangement = Arrangement.spacedBy(10.dp),
    ) {
        Column(modifier = Modifier.weight(1f), verticalArrangement = Arrangement.spacedBy(2.dp)) {
            Text(
                text = headline,
                style = spatialMetaStyle().copy(fontWeight = FontWeight.SemiBold),
                color = titleColor,
            )
            if (!detail.isNullOrBlank()) {
                Text(
                    text = detail,
                    style = spatialMetaStyle(),
                    color = palette.secondaryInk,
                    maxLines = 3,
                    overflow = TextOverflow.Ellipsis,
                )
            }
        }
        RoutinesActionPill(
            label = stringResource(R.string.spacepro_close),
            onClick = onDismiss,
            compact = true,
        )
    }
}

@OptIn(ExperimentalLayoutApi::class)
@Composable
private fun RoutinesTabBody(
    hubGen: Long,
    routinesState: SpatialAssistantRoutinesState,
    cronEnabled: Boolean,
    controlsBusy: Boolean,
    managerMismatched: Boolean,
    editingTaskId: String?,
    editDraft: SpatialRoutineDraft,
    createExpanded: Boolean,
    createDraft: SpatialRoutineDraft,
    confirmingDeleteTaskId: String?,
    confirmingRevokeGrantTaskId: String?,
    onDiscardManagerDraft: () -> Unit,
    onEditingTaskIdChange: (String?) -> Unit,
    onEditDraftChange: (SpatialRoutineDraft) -> Unit,
    onCreateExpandedChange: (Boolean) -> Unit,
    onCreateDraftChange: (SpatialRoutineDraft) -> Unit,
    onConfirmingDeleteTaskIdChange: (String?) -> Unit,
    onConfirmingRevokeGrantTaskIdChange: (String?) -> Unit,
    actions: AssistantRoutinesActions,
) {
    val palette = LocalSpatialPalette.current

    if (!routinesState.tasksSupported) {
        Text(
            text = stringResource(R.string.spacepro_routines_err_unsupported),
            style = spatialMetaStyle(),
            color = PicoTheme.colorScheme.labelSecondary,
        )
        return
    }

    val allTags = remember(routinesState.tasks) { ScheduleTags.collectTags(routinesState.tasks) }
    val visibleTasks = remember(routinesState.tasks, routinesState.selectedTagFilter) {
        SpatialAssistantRoutinesModel.visibleTasks(routinesState.tasks, routinesState.selectedTagFilter)
    }

    Column(
        modifier = Modifier.fillMaxWidth(),
        verticalArrangement = Arrangement.spacedBy(SpatialTokens.GapMin),
    ) {
        if (managerMismatched) {
            Column(
                modifier = Modifier
                    .fillMaxWidth()
                    .clip(RoundedCornerShape(SpatialTokens.ControlRadius))
                    .background(palette.dangerContainer)
                    .border(1.dp, palette.dangerAccent.copy(alpha = 0.45f), RoundedCornerShape(SpatialTokens.ControlRadius))
                    .padding(horizontal = 14.dp, vertical = 10.dp),
                verticalArrangement = Arrangement.spacedBy(8.dp),
            ) {
                Text(
                    text = stringResource(R.string.spacepro_routines_manager_changed_banner),
                    style = spatialMetaStyle().copy(fontWeight = FontWeight.SemiBold),
                    color = if (palette.isDark) Color(0xFFFFB4AE) else palette.dangerAccent,
                )
                RoutinesActionPill(
                    label = stringResource(R.string.spacepro_routines_manager_discard_cta),
                    onClick = onDiscardManagerDraft,
                    enabled = !controlsBusy,
                    tone = RoutinePillTone.DangerSolid,
                    compact = true,
                )
            }
        }

        if (allTags.isNotEmpty()) {
            FlowRow(
                horizontalArrangement = Arrangement.spacedBy(8.dp),
                verticalArrangement = Arrangement.spacedBy(8.dp),
            ) {
                val allSelected = routinesState.selectedTagFilter == null
                RoutinesActionPill(
                    label = stringResource(R.string.spacepro_routines_filter_all),
                    onClick = { actions.onSelectTagFilter(null, hubGen) },
                    tone = if (allSelected) RoutinePillTone.Selected else RoutinePillTone.Neutral,
                    isSelected = allSelected,
                    compact = true,
                )
                allTags.forEach { tag ->
                    val selected = routinesState.selectedTagFilter == tag
                    RoutinesActionPill(
                        label = "#$tag",
                        onClick = { actions.onSelectTagFilter(if (selected) null else tag, hubGen) },
                        tone = if (selected) RoutinePillTone.Selected else RoutinePillTone.Neutral,
                        isSelected = selected,
                        compact = true,
                    )
                }
            }
        }

        if (visibleTasks.isEmpty()) {
            Text(
                text = stringResource(R.string.spacepro_routines_empty),
                style = spatialMetaStyle(),
                color = PicoTheme.colorScheme.labelSecondary,
            )
        } else {
            visibleTasks.forEach { task ->
                val isEditing = editingTaskId == task.id
                val isConfirmingDelete = confirmingDeleteTaskId == task.id
                val isConfirmingRevokeGrant = confirmingRevokeGrantTaskId == task.id
                val lockedByOtherEdit = editingTaskId != null && editingTaskId != task.id
                RoutineCardRow(
                    task = task,
                    isEditing = isEditing,
                    editDraft = if (isEditing) editDraft else SpatialRoutineDraft(),
                    cronEnabled = cronEnabled,
                    cronPreview = routinesState.cronPreview,
                    isConfirmingDelete = isConfirmingDelete,
                    isConfirmingRevokeGrant = isConfirmingRevokeGrant,
                    controlsBusy = controlsBusy || managerMismatched,
                    editSwitchLocked = lockedByOtherEdit,
                    onRunNow = { actions.onRunTaskNow(task.id, hubGen) },
                    onToggleEnabled = { actions.onToggleTaskEnabled(task.id, !task.enabled, hubGen) },
                    onFreshNext = { actions.onFreshNextRun(task.id, hubGen) },
                    onSkipNext = {
                        val at = task.nextRun.orEmpty()
                        if (at.isNotBlank()) actions.onSkipNextRun(task.id, at, hubGen)
                    },
                    onClearSkipNext = {
                        val at = task.skipNextAt.orEmpty()
                        val token = task.skipNextToken.orEmpty()
                        if (at.isNotBlank() && token.isNotBlank()) {
                            actions.onClearSkipNextRun(task.id, at, token, hubGen)
                        }
                    },
                    onStartEdit = {
                        onConfirmingDeleteTaskIdChange(null)
                        onConfirmingRevokeGrantTaskIdChange(null)
                        onEditingTaskIdChange(task.id)
                        onEditDraftChange(
                            SpatialRoutineDraft(
                                title = task.title,
                                prompt = task.prompt,
                                repeats = task.repeats,
                                timeText = task.time.orEmpty().ifBlank { "09:00" },
                                weekdays = task.weekdays,
                                everyMinutesText = task.everyMinutes.takeIf { it > 0 }?.toString() ?: "60",
                                cronText = task.cron.orEmpty(),
                                onceAtText = task.at.orEmpty(),
                                tagsText = task.normalizedTags.joinToString(", "),
                                enabled = task.enabled,
                                freshEachRun = task.startsFreshEachRun,
                                stateText = task.stateNote?.text.orEmpty(),
                            ),
                        )
                    },
                    onEditDraftChange = onEditDraftChange,
                    onPreviewCron = { expr -> actions.onPreviewCron(expr, hubGen) },
                    onSaveEdit = { actions.onSaveRoutine(task.id, editDraft, hubGen) },
                    onCancelEdit = {
                        onEditingTaskIdChange(null)
                        actions.onClearCronPreview(hubGen)
                    },
                    onRequestRevokeGrant = {
                        onEditingTaskIdChange(null)
                        onConfirmingDeleteTaskIdChange(null)
                        onConfirmingRevokeGrantTaskIdChange(task.id)
                    },
                    onConfirmRevokeGrant = {
                        onConfirmingRevokeGrantTaskIdChange(null)
                        actions.onRevokeStartGrant(task.id, null, hubGen)
                    },
                    onCancelRevokeGrant = { onConfirmingRevokeGrantTaskIdChange(null) },
                    onRequestDelete = {
                        onEditingTaskIdChange(null)
                        onConfirmingRevokeGrantTaskIdChange(null)
                        onConfirmingDeleteTaskIdChange(task.id)
                    },
                    onConfirmDelete = {
                        onConfirmingDeleteTaskIdChange(null)
                        actions.onDeleteTask(task.id, hubGen)
                    },
                    onCancelDelete = { onConfirmingDeleteTaskIdChange(null) },
                )
            }
        }

        Column(
            modifier = Modifier
                .fillMaxWidth()
                .clip(RoundedCornerShape(SpatialTokens.ControlRadius))
                .background(palette.controlFill)
                .border(1.dp, palette.subtleBorder, RoundedCornerShape(SpatialTokens.ControlRadius))
                .padding(horizontal = 14.dp, vertical = 12.dp),
            verticalArrangement = Arrangement.spacedBy(10.dp),
        ) {
            Row(
                modifier = Modifier.fillMaxWidth(),
                verticalAlignment = Alignment.CenterVertically,
                horizontalArrangement = Arrangement.spacedBy(10.dp),
            ) {
                Text(
                    text = stringResource(R.string.spacepro_routines_create_title),
                    style = spatialBodyStyle().copy(fontWeight = FontWeight.SemiBold),
                    color = PicoTheme.colorScheme.labelPrimary,
                    modifier = Modifier.weight(1f),
                )
                RoutinesActionPill(
                    label = if (createExpanded) stringResource(R.string.spacepro_close) else stringResource(R.string.spacepro_routines_create_toggle),
                    onClick = { onCreateExpandedChange(!createExpanded) },
                    enabled = !controlsBusy && !managerMismatched,
                    tone = if (createExpanded) RoutinePillTone.Neutral else RoutinePillTone.Primary,
                    compact = true,
                )
            }
            if (createExpanded) {
                RoutineEditorForm(
                    draft = createDraft,
                    isEditingExisting = false,
                    cronEnabled = cronEnabled,
                    cronPreview = routinesState.cronPreview,
                    enabled = !controlsBusy && !managerMismatched,
                    onDraftChange = onCreateDraftChange,
                    onPreviewCron = { expr -> actions.onPreviewCron(expr, hubGen) },
                )
                val canCreate = !controlsBusy &&
                    !managerMismatched &&
                    createDraft.title.trim().isNotEmpty() &&
                    createDraft.prompt.trim().isNotEmpty()
                RoutinesActionPill(
                    label = stringResource(R.string.spacepro_routines_create_cta),
                    onClick = { actions.onSaveRoutine(null, createDraft, hubGen) },
                    enabled = canCreate,
                    tone = RoutinePillTone.Primary,
                )
            }
        }
    }
}

@OptIn(ExperimentalLayoutApi::class)
@Composable
private fun RoutineCardRow(
    task: ScheduledTask,
    isEditing: Boolean,
    editDraft: SpatialRoutineDraft,
    cronEnabled: Boolean,
    cronPreview: SpatialCronPreviewState,
    isConfirmingDelete: Boolean,
    isConfirmingRevokeGrant: Boolean,
    controlsBusy: Boolean,
    editSwitchLocked: Boolean,
    onRunNow: () -> Unit,
    onToggleEnabled: () -> Unit,
    onFreshNext: () -> Unit,
    onSkipNext: () -> Unit,
    onClearSkipNext: () -> Unit,
    onStartEdit: () -> Unit,
    onEditDraftChange: (SpatialRoutineDraft) -> Unit,
    onPreviewCron: (String) -> Unit,
    onSaveEdit: () -> Unit,
    onCancelEdit: () -> Unit,
    onRequestRevokeGrant: () -> Unit,
    onConfirmRevokeGrant: () -> Unit,
    onCancelRevokeGrant: () -> Unit,
    onRequestDelete: () -> Unit,
    onConfirmDelete: () -> Unit,
    onCancelDelete: () -> Unit,
) {
    val palette = LocalSpatialPalette.current
    Column(
        modifier = Modifier
            .fillMaxWidth()
            .clip(RoundedCornerShape(SpatialTokens.ControlRadius))
            .background(palette.controlFill)
            .border(1.dp, palette.subtleBorder, RoundedCornerShape(SpatialTokens.ControlRadius))
            .padding(horizontal = 14.dp, vertical = 12.dp),
        verticalArrangement = Arrangement.spacedBy(8.dp),
    ) {
        Row(
            modifier = Modifier.fillMaxWidth(),
            verticalAlignment = Alignment.CenterVertically,
            horizontalArrangement = Arrangement.spacedBy(8.dp),
        ) {
            Text(
                text = task.title.ifBlank { task.id },
                style = spatialBodyStyle().copy(fontWeight = FontWeight.SemiBold),
                color = PicoTheme.colorScheme.labelPrimary,
                maxLines = 1,
                overflow = TextOverflow.Ellipsis,
                modifier = Modifier.weight(1f),
            )
            RoutinesBadgePill(
                text = if (task.enabled) stringResource(R.string.spacepro_routines_status_enabled) else stringResource(R.string.spacepro_routines_status_paused),
                containerColor = if (task.enabled) palette.selectedSurface else palette.readingInset,
                contentColor = if (task.enabled) palette.strongAccentInk else palette.secondaryInk,
            )
            if (!task.lastPhase.isNullOrBlank() || !task.lastStatus.isNullOrBlank()) {
                RunPhaseBadge(phase = task.resolvedLastPhase)
            }
        }

        Text(
            text = formatTaskScheduleSummary(task),
            style = spatialMetaStyle(),
            color = palette.strongAccentInk,
            maxLines = 2,
            overflow = TextOverflow.Ellipsis,
        )

        if (isEditing) {
            RoutineEditorForm(
                draft = editDraft,
                isEditingExisting = true,
                cronEnabled = cronEnabled,
                cronPreview = cronPreview,
                enabled = !controlsBusy,
                onDraftChange = onEditDraftChange,
                onPreviewCron = onPreviewCron,
            )
            Row(horizontalArrangement = Arrangement.spacedBy(10.dp)) {
                RoutinesActionPill(
                    label = stringResource(R.string.spacepro_memory_save),
                    onClick = onSaveEdit,
                    enabled = !controlsBusy && editDraft.title.trim().isNotEmpty() && editDraft.prompt.trim().isNotEmpty(),
                    tone = RoutinePillTone.Primary,
                    compact = true,
                )
                RoutinesActionPill(
                    label = stringResource(R.string.spacepro_cancel),
                    onClick = onCancelEdit,
                    enabled = !controlsBusy,
                    tone = RoutinePillTone.Neutral,
                    compact = true,
                )
            }
            return
        }

        if (task.prompt.isNotBlank()) {
            Text(
                text = task.prompt,
                style = spatialMetaStyle(),
                color = PicoTheme.colorScheme.labelSecondary,
                maxLines = 2,
                overflow = TextOverflow.Ellipsis,
            )
        }

        val metaParts = buildList {
            task.nextRun?.takeIf(String::isNotBlank)?.let { next ->
                add(stringResource(R.string.spacepro_routines_next_run_fmt, formatShortStamp(next)))
            }
            if (SpatialAssistantRoutinesModel.hasPendingSkip(task)) {
                add(stringResource(R.string.spacepro_routines_skip_pending_fmt, formatShortStamp(task.skipNextAt.orEmpty())))
            }
        }
        if (metaParts.isNotEmpty()) {
            Text(
                text = metaParts.joinToString(" · "),
                style = spatialMetaStyle(),
                color = PicoTheme.colorScheme.labelTertiary,
                maxLines = 2,
                overflow = TextOverflow.Ellipsis,
            )
        }

        if (task.normalizedTags.isNotEmpty() || task.startGrant?.kinds?.isNotEmpty() == true) {
            FlowRow(
                horizontalArrangement = Arrangement.spacedBy(6.dp),
                verticalArrangement = Arrangement.spacedBy(6.dp),
            ) {
                task.normalizedTags.forEach { tag ->
                    RoutinesBadgePill(
                        text = "#$tag",
                        containerColor = palette.readingInset,
                        contentColor = palette.secondaryInk,
                    )
                }
                if (task.startGrant?.kinds?.isNotEmpty() == true) {
                    RoutinesBadgePill(
                        text = stringResource(R.string.spacepro_routines_start_grant_badge),
                        containerColor = palette.selectedSurface,
                        contentColor = palette.strongAccentInk,
                    )
                }
            }
        }

        if (isConfirmingDelete) {
            RoutinesDestructiveConfirmRow(
                prompt = stringResource(R.string.spacepro_routines_delete_confirm),
                confirmLabel = stringResource(R.string.spacepro_routines_delete_confirm_cta),
                busy = controlsBusy,
                onConfirm = onConfirmDelete,
                onCancel = onCancelDelete,
            )
        } else if (isConfirmingRevokeGrant) {
            RoutinesDestructiveConfirmRow(
                prompt = stringResource(R.string.spacepro_routines_revoke_grant_confirm),
                confirmLabel = stringResource(R.string.spacepro_routines_revoke_grant_confirm_cta),
                busy = controlsBusy,
                onConfirm = onConfirmRevokeGrant,
                onCancel = onCancelRevokeGrant,
            )
        } else {
            FlowRow(
                horizontalArrangement = Arrangement.spacedBy(8.dp),
                verticalArrangement = Arrangement.spacedBy(8.dp),
            ) {
                RoutinesActionPill(
                    label = stringResource(R.string.spacepro_routines_run_now),
                    onClick = onRunNow,
                    enabled = !controlsBusy,
                    tone = RoutinePillTone.Primary,
                    compact = true,
                )
                RoutinesActionPill(
                    label = if (task.enabled) stringResource(R.string.spacepro_routines_pause) else stringResource(R.string.spacepro_routines_enable),
                    onClick = onToggleEnabled,
                    enabled = !controlsBusy,
                    tone = RoutinePillTone.Neutral,
                    compact = true,
                )
                if (SpatialAssistantRoutinesModel.hasPendingSkip(task)) {
                    RoutinesActionPill(
                        label = stringResource(R.string.spacepro_routines_undo_skip),
                        onClick = onClearSkipNext,
                        enabled = !controlsBusy,
                        tone = RoutinePillTone.Selected,
                        compact = true,
                    )
                } else if (SpatialAssistantRoutinesModel.isTaskSkippable(task)) {
                    RoutinesActionPill(
                        label = stringResource(R.string.spacepro_routines_skip_next),
                        onClick = onSkipNext,
                        enabled = !controlsBusy,
                        tone = RoutinePillTone.Neutral,
                        compact = true,
                    )
                }
                if (task.repeats != ScheduledTask.ONCE) {
                    RoutinesActionPill(
                        label = stringResource(R.string.spacepro_routines_fresh_next),
                        onClick = onFreshNext,
                        enabled = !controlsBusy,
                        tone = RoutinePillTone.Neutral,
                        compact = true,
                    )
                }
                RoutinesActionPill(
                    label = stringResource(R.string.spacepro_memory_edit),
                    onClick = onStartEdit,
                    enabled = !controlsBusy && !editSwitchLocked,
                    tone = RoutinePillTone.Neutral,
                    compact = true,
                )
                if (task.startGrant?.kinds?.isNotEmpty() == true) {
                    RoutinesActionPill(
                        label = stringResource(R.string.spacepro_routines_revoke_grant),
                        onClick = onRequestRevokeGrant,
                        enabled = !controlsBusy && !editSwitchLocked,
                        tone = RoutinePillTone.DangerSubtle,
                        compact = true,
                    )
                }
                Spacer(modifier = Modifier.width(SpatialTokens.DestructiveGap - 8.dp))
                RoutinesActionPill(
                    label = stringResource(R.string.spacepro_memory_delete),
                    onClick = onRequestDelete,
                    enabled = !controlsBusy && !editSwitchLocked,
                    tone = RoutinePillTone.DangerSubtle,
                    compact = true,
                )
            }
        }
    }
}

@OptIn(ExperimentalLayoutApi::class)
@Composable
private fun RoutineEditorForm(
    draft: SpatialRoutineDraft,
    isEditingExisting: Boolean,
    cronEnabled: Boolean,
    cronPreview: SpatialCronPreviewState,
    enabled: Boolean,
    onDraftChange: (SpatialRoutineDraft) -> Unit,
    onPreviewCron: (String) -> Unit,
) {
    val palette = LocalSpatialPalette.current
    Column(verticalArrangement = Arrangement.spacedBy(8.dp)) {
        RoutinesInlineTextField(
            value = draft.title,
            onValueChange = { onDraftChange(draft.copy(title = it)) },
            placeholder = stringResource(R.string.spacepro_routines_field_title),
            enabled = enabled,
            singleLine = true,
        )
        RoutinesInlineTextField(
            value = draft.prompt,
            onValueChange = { onDraftChange(draft.copy(prompt = it)) },
            placeholder = stringResource(R.string.spacepro_routines_field_prompt),
            enabled = enabled,
            singleLine = false,
            minLines = 3,
        )
        FlowRow(
            horizontalArrangement = Arrangement.spacedBy(8.dp),
            verticalArrangement = Arrangement.spacedBy(8.dp),
        ) {
            val modes = buildList {
                add(ScheduledTask.DAILY to R.string.spacepro_routines_repeat_daily)
                add(ScheduledTask.INTERVAL to R.string.spacepro_routines_repeat_interval)
                if (cronEnabled || draft.repeats == ScheduledTask.CRON) {
                    add(ScheduledTask.CRON to R.string.spacepro_routines_repeat_cron)
                }
                add(ScheduledTask.ONCE to R.string.spacepro_routines_repeat_once)
            }
            modes.forEach { (mode, labelRes) ->
                val selected = draft.repeats == mode
                RoutinesActionPill(
                    label = stringResource(labelRes),
                    onClick = { onDraftChange(draft.copy(repeats = mode)) },
                    enabled = enabled,
                    tone = if (selected) RoutinePillTone.Selected else RoutinePillTone.Neutral,
                    isSelected = selected,
                    compact = true,
                )
            }
        }

        when (draft.repeats) {
            ScheduledTask.DAILY -> {
                RoutinesInlineTextField(
                    value = draft.timeText,
                    onValueChange = { onDraftChange(draft.copy(timeText = it)) },
                    placeholder = stringResource(R.string.spacepro_routines_field_time_hint),
                    enabled = enabled,
                    singleLine = true,
                )
            }
            ScheduledTask.INTERVAL -> {
                RoutinesInlineTextField(
                    value = draft.everyMinutesText,
                    onValueChange = { onDraftChange(draft.copy(everyMinutesText = it)) },
                    placeholder = stringResource(R.string.spacepro_routines_field_interval_hint),
                    enabled = enabled,
                    singleLine = true,
                )
            }
            ScheduledTask.CRON -> {
                Row(
                    modifier = Modifier.fillMaxWidth(),
                    verticalAlignment = Alignment.CenterVertically,
                    horizontalArrangement = Arrangement.spacedBy(8.dp),
                ) {
                    RoutinesInlineTextField(
                        value = draft.cronText,
                        onValueChange = { onDraftChange(draft.copy(cronText = it)) },
                        placeholder = stringResource(R.string.spacepro_routines_field_cron_hint),
                        enabled = enabled,
                        singleLine = true,
                        modifier = Modifier.weight(1f),
                    )
                    RoutinesActionPill(
                        label = stringResource(R.string.spacepro_routines_preview_cron),
                        onClick = { onPreviewCron(draft.cronText) },
                        enabled = enabled && draft.cronText.trim().isNotEmpty() && !cronPreview.loading,
                        tone = RoutinePillTone.Neutral,
                        compact = true,
                    )
                }
                if (cronPreview.expression == draft.cronText.trim() && cronPreview.expression.isNotEmpty()) {
                    val previewText = when {
                        cronPreview.loading -> stringResource(R.string.spacepro_routines_cron_preview_loading)
                        cronPreview.preview != null -> {
                            val nextSample = cronPreview.preview.nextRuns.firstOrNull()?.let(::formatShortStamp).orEmpty()
                            if (nextSample.isNotEmpty()) {
                                "${cronPreview.preview.text} · $nextSample"
                            } else {
                                cronPreview.preview.text
                            }
                        }
                        cronPreview.errorDetail != null -> stringResource(R.string.spacepro_routines_err_schedule)
                        else -> ""
                    }
                    if (previewText.isNotEmpty()) {
                        Text(
                            text = previewText,
                            style = spatialMetaStyle(),
                            color = if (cronPreview.errorDetail != null) {
                                if (palette.isDark) Color(0xFFFFB4AE) else palette.dangerAccent
                            } else {
                                palette.strongAccentInk
                            },
                        )
                    }
                }
            }
            ScheduledTask.ONCE -> {
                RoutinesInlineTextField(
                    value = draft.onceAtText,
                    onValueChange = { onDraftChange(draft.copy(onceAtText = it)) },
                    placeholder = stringResource(R.string.spacepro_routines_field_once_hint),
                    enabled = enabled,
                    singleLine = true,
                )
            }
        }

        RoutinesInlineTextField(
            value = draft.tagsText,
            onValueChange = { onDraftChange(draft.copy(tagsText = it)) },
            placeholder = stringResource(R.string.spacepro_routines_field_tags_hint),
            enabled = enabled,
            singleLine = true,
        )

        if (draft.repeats != ScheduledTask.ONCE) {
            RoutinesActionPill(
                label = stringResource(
                    if (draft.freshEachRun) R.string.spacepro_routines_fresh_each_on else R.string.spacepro_routines_fresh_each_off,
                ),
                onClick = { onDraftChange(draft.copy(freshEachRun = !draft.freshEachRun)) },
                enabled = enabled,
                tone = if (draft.freshEachRun) RoutinePillTone.Selected else RoutinePillTone.Neutral,
                isSelected = draft.freshEachRun,
                compact = true,
            )
            if (isEditingExisting) {
                val noteValue = draft.stateText.orEmpty()
                val byteCount = noteValue.toByteArray(Charsets.UTF_8).size
                RoutinesInlineTextField(
                    value = noteValue,
                    onValueChange = { onDraftChange(draft.copy(stateText = it)) },
                    placeholder = stringResource(R.string.spacepro_routines_field_state_note_hint),
                    enabled = enabled,
                    singleLine = false,
                    minLines = 2,
                )
                Text(
                    text = stringResource(
                        R.string.spacepro_routines_state_note_bytes_fmt,
                        byteCount,
                        ScheduledTask.STATE_NOTE_MAX_BYTES,
                    ),
                    style = spatialMetaStyle(),
                    color = if (byteCount > ScheduledTask.STATE_NOTE_MAX_BYTES) {
                        if (palette.isDark) Color(0xFFFFB4AE) else palette.dangerAccent
                    } else {
                        PicoTheme.colorScheme.labelTertiary
                    },
                )
            }
        }
    }
}

@Composable
private fun RunsTabBody(
    hubGen: Long,
    routinesState: SpatialAssistantRoutinesState,
    controlsBusy: Boolean,
    actions: AssistantRoutinesActions,
) {
    val palette = LocalSpatialPalette.current
    if (!routinesState.runsSupported) {
        Text(
            text = stringResource(R.string.spacepro_routines_err_unsupported),
            style = spatialMetaStyle(),
            color = PicoTheme.colorScheme.labelSecondary,
        )
        return
    }
    if (routinesState.runs.isEmpty()) {
        Text(
            text = stringResource(R.string.spacepro_routines_runs_empty),
            style = spatialMetaStyle(),
            color = PicoTheme.colorScheme.labelSecondary,
        )
        return
    }
    Column(
        modifier = Modifier.fillMaxWidth(),
        verticalArrangement = Arrangement.spacedBy(SpatialTokens.GapMin),
    ) {
        routinesState.runs.take(20).forEach { run ->
            RunHistoryRow(
                run = run,
                controlsBusy = controlsBusy,
                onOpenSession = { key -> actions.onOpenRunSession(key, hubGen) },
            )
        }
    }
}

@Composable
private fun RunHistoryRow(
    run: Run,
    controlsBusy: Boolean,
    onOpenSession: (SessionKey) -> Unit,
) {
    val palette = LocalSpatialPalette.current
    val sessionKey = run.machineId?.takeIf(String::isNotBlank)?.let { m ->
        run.sessionId?.takeIf(String::isNotBlank)?.let { s -> SessionKey(m, s) }
    } ?: run.originMachineId?.takeIf(String::isNotBlank)?.let { m ->
        run.originSessionId?.takeIf(String::isNotBlank)?.let { s -> SessionKey(m, s) }
    }
    Column(
        modifier = Modifier
            .fillMaxWidth()
            .clip(RoundedCornerShape(SpatialTokens.ControlRadius))
            .background(palette.controlFill)
            .border(1.dp, palette.subtleBorder, RoundedCornerShape(SpatialTokens.ControlRadius))
            .padding(horizontal = 14.dp, vertical = 12.dp),
        verticalArrangement = Arrangement.spacedBy(6.dp),
    ) {
        Row(
            modifier = Modifier.fillMaxWidth(),
            verticalAlignment = Alignment.CenterVertically,
            horizontalArrangement = Arrangement.spacedBy(8.dp),
        ) {
            Text(
                text = run.title.ifBlank { run.kind.ifBlank { run.id } },
                style = spatialBodyStyle().copy(fontWeight = FontWeight.SemiBold),
                color = PicoTheme.colorScheme.labelPrimary,
                maxLines = 1,
                overflow = TextOverflow.Ellipsis,
                modifier = Modifier.weight(1f),
            )
            RunPhaseBadge(phase = run.resolvedPhase)
        }
        val detailLine = when {
            !run.error.isNullOrBlank() -> run.error!!
            !run.summary.isNullOrBlank() -> run.summary!!
            run.ownerSkipped -> stringResource(R.string.spacepro_routines_run_owner_skipped)
            else -> null
        }
        if (!detailLine.isNullOrBlank()) {
            Text(
                text = detailLine,
                style = spatialMetaStyle(),
                color = if (!run.error.isNullOrBlank()) {
                    if (palette.isDark) Color(0xFFFFB4AE) else palette.dangerAccent
                } else {
                    PicoTheme.colorScheme.labelSecondary
                },
                maxLines = 3,
                overflow = TextOverflow.Ellipsis,
            )
        }
        Row(
            modifier = Modifier.fillMaxWidth(),
            verticalAlignment = Alignment.CenterVertically,
            horizontalArrangement = Arrangement.spacedBy(10.dp),
        ) {
            Text(
                text = formatShortStamp(run.at ?: run.due.orEmpty()),
                style = spatialMetaStyle(),
                color = PicoTheme.colorScheme.labelTertiary,
                modifier = Modifier.weight(1f),
                maxLines = 1,
            )
            if (sessionKey != null) {
                RoutinesActionPill(
                    label = stringResource(R.string.spacepro_routines_open_run_chat),
                    onClick = { onOpenSession(sessionKey) },
                    enabled = !controlsBusy,
                    tone = RoutinePillTone.Neutral,
                    compact = true,
                )
            }
        }
    }
}

@OptIn(ExperimentalLayoutApi::class)
@Composable
private fun WatchesTabBody(
    hubGen: Long,
    routinesState: SpatialAssistantRoutinesState,
    controlsBusy: Boolean,
    actions: AssistantRoutinesActions,
) {
    val palette = LocalSpatialPalette.current
    var filter by remember(hubGen) { mutableStateOf(SpatialWatchFilter.All) }
    var confirmingDeleteWatchId by remember(hubGen) { mutableStateOf<String?>(null) }

    LaunchedEffect(routinesState.watches) {
        val ids = routinesState.watches.mapTo(HashSet()) { it.id }
        if (confirmingDeleteWatchId != null && confirmingDeleteWatchId !in ids) {
            confirmingDeleteWatchId = null
        }
    }

    if (!routinesState.watchesSupported) {
        Text(
            text = stringResource(R.string.spacepro_routines_err_watches_unsupported),
            style = spatialMetaStyle(),
            color = PicoTheme.colorScheme.labelSecondary,
        )
        return
    }
    if (routinesState.watchesForbidden) {
        Text(
            text = stringResource(R.string.spacepro_routines_err_watches_forbidden),
            style = spatialMetaStyle(),
            color = if (palette.isDark) Color(0xFFFFB4AE) else palette.dangerAccent,
        )
        return
    }

    val counts = routinesState.watchCounts
    val visible = remember(routinesState.watches, filter) {
        SpatialAssistantRoutinesModel.visibleWatches(routinesState.watches, filter)
    }

    Column(
        modifier = Modifier.fillMaxWidth(),
        verticalArrangement = Arrangement.spacedBy(SpatialTokens.GapMin),
    ) {
        FlowRow(
            horizontalArrangement = Arrangement.spacedBy(8.dp),
            verticalArrangement = Arrangement.spacedBy(8.dp),
        ) {
            listOf(
                SpatialWatchFilter.All to stringResource(R.string.spacepro_routines_watch_filter_all, counts.total),
                SpatialWatchFilter.Active to stringResource(R.string.spacepro_routines_watch_filter_active, counts.active),
                SpatialWatchFilter.Paused to stringResource(R.string.spacepro_routines_watch_filter_paused, counts.paused),
                SpatialWatchFilter.Completed to stringResource(R.string.spacepro_routines_watch_filter_completed, counts.completed),
            ).forEach { (item, label) ->
                val selected = filter == item
                RoutinesActionPill(
                    label = label,
                    onClick = { filter = item },
                    tone = if (selected) RoutinePillTone.Selected else RoutinePillTone.Neutral,
                    isSelected = selected,
                    compact = true,
                )
            }
        }

        if (visible.isEmpty()) {
            Text(
                text = stringResource(R.string.spacepro_routines_watches_empty),
                style = spatialMetaStyle(),
                color = PicoTheme.colorScheme.labelSecondary,
            )
        } else {
            visible.forEach { watch ->
                WatchCardRow(
                    watch = watch,
                    isConfirmingDelete = confirmingDeleteWatchId == watch.id,
                    controlsBusy = controlsBusy,
                    onPause = { actions.onPauseWatch(watch.id, hubGen) },
                    onResume = { actions.onResumeWatch(watch.id, hubGen) },
                    onRequestDelete = { confirmingDeleteWatchId = watch.id },
                    onConfirmDelete = {
                        confirmingDeleteWatchId = null
                        actions.onDeleteWatch(watch.id, hubGen)
                    },
                    onCancelDelete = { confirmingDeleteWatchId = null },
                )
            }
        }
    }
}

@OptIn(ExperimentalLayoutApi::class)
@Composable
private fun WatchCardRow(
    watch: ExternalWatch,
    isConfirmingDelete: Boolean,
    controlsBusy: Boolean,
    onPause: () -> Unit,
    onResume: () -> Unit,
    onRequestDelete: () -> Unit,
    onConfirmDelete: () -> Unit,
    onCancelDelete: () -> Unit,
) {
    val palette = LocalSpatialPalette.current
    val statusText = watch.statusLabel.ifBlank {
        when (watch.status) {
            ExternalWatchStatus.Active -> stringResource(R.string.spacepro_routines_watch_status_active)
            ExternalWatchStatus.Paused -> stringResource(R.string.spacepro_routines_watch_status_paused)
            ExternalWatchStatus.Completed -> stringResource(R.string.spacepro_routines_watch_status_completed)
            is ExternalWatchStatus.Other -> watch.status.raw
        }
    }
    val statusFill = when (watch.status) {
        ExternalWatchStatus.Active -> palette.selectedSurface
        ExternalWatchStatus.Paused -> palette.readingInset
        ExternalWatchStatus.Completed -> palette.readingInset
        is ExternalWatchStatus.Other -> palette.readingInset
    }
    val statusInk = when (watch.status) {
        ExternalWatchStatus.Active -> palette.strongAccentInk
        ExternalWatchStatus.Paused -> palette.secondaryInk
        ExternalWatchStatus.Completed -> palette.positiveText
        is ExternalWatchStatus.Other -> palette.secondaryInk
    }
    Column(
        modifier = Modifier
            .fillMaxWidth()
            .clip(RoundedCornerShape(SpatialTokens.ControlRadius))
            .background(palette.controlFill)
            .border(1.dp, palette.subtleBorder, RoundedCornerShape(SpatialTokens.ControlRadius))
            .padding(horizontal = 14.dp, vertical = 12.dp),
        verticalArrangement = Arrangement.spacedBy(8.dp),
    ) {
        Row(
            modifier = Modifier.fillMaxWidth(),
            verticalAlignment = Alignment.CenterVertically,
            horizontalArrangement = Arrangement.spacedBy(8.dp),
        ) {
            Text(
                text = watch.title.ifBlank { watch.id },
                style = spatialBodyStyle().copy(fontWeight = FontWeight.SemiBold),
                color = PicoTheme.colorScheme.labelPrimary,
                maxLines = 1,
                overflow = TextOverflow.Ellipsis,
                modifier = Modifier.weight(1f),
            )
            RoutinesBadgePill(text = statusText, containerColor = statusFill, contentColor = statusInk)
        }
        val sourceLine = listOfNotNull(
            watch.sourceLabel.takeIf(String::isNotBlank) ?: watch.source.takeIf(String::isNotBlank),
            watch.sourceDetail?.takeIf(String::isNotBlank),
            watch.onMatchLabel.takeIf(String::isNotBlank) ?: when (watch.onMatch) {
                ExternalWatchAction.Wake -> stringResource(R.string.spacepro_routines_watch_action_wake)
                ExternalWatchAction.Notify -> stringResource(R.string.spacepro_routines_watch_action_notify)
                is ExternalWatchAction.Other -> watch.onMatch.raw
            },
            watch.lifecycleLabel.takeIf(String::isNotBlank),
        ).joinToString(" · ")
        if (sourceLine.isNotEmpty()) {
            Text(
                text = sourceLine,
                style = spatialMetaStyle(),
                color = palette.strongAccentInk,
                maxLines = 2,
                overflow = TextOverflow.Ellipsis,
            )
        }
        if (watch.matchSummary.isNotBlank()) {
            Text(
                text = watch.matchSummary,
                style = spatialMetaStyle(),
                color = PicoTheme.colorScheme.labelSecondary,
                maxLines = 2,
                overflow = TextOverflow.Ellipsis,
            )
        }
        val triggerMeta = buildList {
            if (watch.triggerCount > 0) {
                add(stringResource(R.string.spacepro_routines_watch_triggers_fmt, watch.triggerCount))
            }
            watch.lastTriggeredAt?.takeIf(String::isNotBlank)?.let { last ->
                add(formatShortStamp(last))
            }
        }.joinToString(" · ")
        if (triggerMeta.isNotEmpty()) {
            Text(
                text = triggerMeta,
                style = spatialMetaStyle(),
                color = PicoTheme.colorScheme.labelTertiary,
                maxLines = 1,
            )
        }
        if (isConfirmingDelete) {
            RoutinesDestructiveConfirmRow(
                prompt = stringResource(R.string.spacepro_routines_watch_delete_confirm),
                confirmLabel = stringResource(R.string.spacepro_routines_watch_delete_confirm_cta),
                busy = controlsBusy,
                onConfirm = onConfirmDelete,
                onCancel = onCancelDelete,
            )
        } else {
            FlowRow(
                horizontalArrangement = Arrangement.spacedBy(8.dp),
                verticalArrangement = Arrangement.spacedBy(8.dp),
            ) {
                if (SpatialAssistantRoutinesModel.canPauseWatch(watch)) {
                    RoutinesActionPill(
                        label = stringResource(R.string.spacepro_routines_pause),
                        onClick = onPause,
                        enabled = !controlsBusy,
                        tone = RoutinePillTone.Neutral,
                        compact = true,
                    )
                }
                if (SpatialAssistantRoutinesModel.canResumeWatch(watch)) {
                    RoutinesActionPill(
                        label = stringResource(R.string.spacepro_routines_resume),
                        onClick = onResume,
                        enabled = !controlsBusy,
                        tone = RoutinePillTone.Primary,
                        compact = true,
                    )
                }
                Spacer(modifier = Modifier.width(SpatialTokens.DestructiveGap - 8.dp))
                RoutinesActionPill(
                    label = stringResource(R.string.spacepro_memory_delete),
                    onClick = onRequestDelete,
                    enabled = !controlsBusy,
                    tone = RoutinePillTone.DangerSubtle,
                    compact = true,
                )
            }
        }
    }
}

@Composable
private fun RunPhaseBadge(phase: ScheduledRunPhase) {
    val palette = LocalSpatialPalette.current
    val (label, bg, fg) = when (phase) {
        ScheduledRunPhase.Succeeded -> Triple(
            stringResource(R.string.spacepro_routines_phase_succeeded),
            palette.readingInset,
            palette.positiveText,
        )
        ScheduledRunPhase.Running -> Triple(
            stringResource(R.string.spacepro_routines_phase_running),
            palette.selectedSurface,
            palette.strongAccentInk,
        )
        ScheduledRunPhase.Accepted -> Triple(
            stringResource(R.string.spacepro_routines_phase_accepted),
            palette.selectedSurface,
            palette.strongAccentInk,
        )
        ScheduledRunPhase.Failed -> Triple(
            stringResource(R.string.spacepro_routines_phase_failed),
            palette.dangerContainer,
            if (palette.isDark) Color(0xFFFFB4AE) else palette.dangerAccent,
        )
        ScheduledRunPhase.Skipped -> Triple(
            stringResource(R.string.spacepro_routines_phase_skipped),
            palette.readingInset,
            palette.secondaryInk,
        )
        ScheduledRunPhase.LegacyRan -> Triple(
            stringResource(R.string.spacepro_routines_phase_ran),
            palette.readingInset,
            palette.secondaryInk,
        )
        ScheduledRunPhase.Unconfirmed, is ScheduledRunPhase.Unknown -> Triple(
            stringResource(R.string.spacepro_routines_phase_unconfirmed),
            palette.readingInset,
            palette.secondaryInk,
        )
    }
    RoutinesBadgePill(text = label, containerColor = bg, contentColor = fg)
}

@Composable
private fun formatTaskScheduleSummary(task: ScheduledTask): String = when (task.repeats) {
    ScheduledTask.DAILY -> stringResource(
        R.string.spacepro_routines_sched_daily_fmt,
        task.time.orEmpty().ifBlank { "—" },
    )
    ScheduledTask.INTERVAL -> stringResource(
        R.string.spacepro_routines_sched_interval_fmt,
        task.everyMinutes.coerceAtLeast(1),
    )
    ScheduledTask.CRON -> task.cronText?.takeIf(String::isNotBlank)
        ?: task.cron?.takeIf(String::isNotBlank)
        ?: stringResource(R.string.spacepro_routines_repeat_cron)
    ScheduledTask.ONCE -> stringResource(
        R.string.spacepro_routines_sched_once_fmt,
        formatShortStamp(task.at.orEmpty()),
    )
    else -> task.repeats
}

private fun formatShortStamp(iso: String): String =
    iso.trim().take(16).replace('T', ' ').ifBlank { "—" }
