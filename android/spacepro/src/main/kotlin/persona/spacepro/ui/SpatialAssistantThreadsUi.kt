package persona.spacepro.ui

import androidx.compose.foundation.background
import androidx.compose.foundation.border
import androidx.compose.foundation.clickable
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
import androidx.compose.foundation.layout.size
import androidx.compose.foundation.layout.width
import androidx.compose.foundation.selection.selectable
import androidx.compose.foundation.selection.selectableGroup
import androidx.compose.foundation.shape.CircleShape
import androidx.compose.foundation.shape.RoundedCornerShape
import androidx.compose.runtime.Composable
import androidx.compose.runtime.LaunchedEffect
import androidx.compose.runtime.getValue
import androidx.compose.runtime.mutableStateOf
import androidx.compose.runtime.remember
import androidx.compose.runtime.saveable.rememberSaveable
import androidx.compose.runtime.setValue
import androidx.compose.ui.Alignment
import androidx.compose.ui.Modifier
import androidx.compose.ui.draw.clip
import androidx.compose.ui.graphics.Color
import androidx.compose.ui.res.stringResource
import androidx.compose.ui.semantics.Role
import androidx.compose.ui.text.style.TextOverflow
import androidx.compose.ui.unit.dp
import com.pico.spatial.ui.design.Button
import com.pico.spatial.ui.design.ButtonDefaults
import com.pico.spatial.ui.design.PicoTheme
import com.pico.spatial.ui.design.Text
import com.pico.spatial.ui.design.TextField
import persona.core.contracts.Session
import persona.core.contracts.SessionKey
import persona.core.contracts.api.CONVERSATION_GROUPS_MAX
import persona.core.contracts.api.ConversationGroup
import persona.core.contracts.api.ConversationGroupColors
import persona.core.domain.nextConversationGroupColor
import persona.spacepro.R
import persona.spacepro.state.SpatialAssistantThreadsErrorKind
import persona.spacepro.state.SpatialAssistantThreadsModel
import persona.spacepro.state.SpatialAssistantThreadsNoticeKind
import persona.spacepro.state.SpatialAssistantThreadsState
import persona.spacepro.state.SpatialAssistantThreadsTab
import persona.spacepro.state.SpatialTranscriptActionsModel
import persona.spacepro.state.SpatialUiState

/** Generation-fenced callbacks for Wave 40 native Assistant Thread & Group Management. */
class AssistantThreadsActions(
    val onRefresh: (includeArchived: Boolean, expectedHubGen: Long) -> Unit,
    val onOpenThread: (sessionKey: SessionKey, expectedHubGen: Long) -> Unit,
    val onRenameThread: (sessionKey: SessionKey, newTitle: String, expectedHubGen: Long) -> Unit,
    val onTogglePin: (sessionKey: SessionKey, expectedHubGen: Long) -> Unit,
    val onArchiveThread: (sessionKey: SessionKey, expectedHubGen: Long) -> Unit,
    val onUnarchiveThread: (sessionKey: SessionKey, expectedHubGen: Long) -> Unit,
    val onCompactThread: (sessionKey: SessionKey, expectedHubGen: Long) -> Unit,
    val onDeleteThread: (sessionKey: SessionKey, expectedHubGen: Long) -> Unit,
    val onStartNewMain: (carrySummary: Boolean, expectedHubGen: Long) -> Unit,
    val onClearMain: (expectedHubGen: Long) -> Unit,
    val onSetThreadGroup: (sessionKey: SessionKey, groupTag: String, expectedHubGen: Long) -> Unit,
    val onCreateGroup: (name: String, color: String?, expectedHubGen: Long) -> Unit,
    val onRenameGroup: (fromTag: String, toName: String, expectedHubGen: Long) -> Unit,
    val onReorderGroup: (tag: String, delta: Int, expectedHubGen: Long) -> Unit,
    val onRecolorGroup: (tag: String, color: String, expectedHubGen: Long) -> Unit,
    val onDeleteGroup: (tag: String, expectedHubGen: Long) -> Unit,
    val onDismissFeedback: (expectedHubGen: Long) -> Unit,
)

private enum class MainThreadConfirmKind { NewCarrySummary, NewFresh, ClearContext }

@Composable
internal fun SpatialAssistantThreadsSection(
    state: SpatialUiState,
    actions: AssistantThreadsActions,
) {
    val threadsState = state.assistantThreads
    val hubGen = threadsState.hubGeneration
    var expanded by rememberSaveable(hubGen) { mutableStateOf(false) }
    var activeTab by rememberSaveable(hubGen) { mutableStateOf(SpatialAssistantThreadsTab.Active) }
    val activeManager = remember(state.activeAssistantSession, threadsState.loadedManager) {
        val active = state.activeAssistantSession
        if (active != null) {
            SpatialAssistantThreadsModel.normalizeManager(active.manager)
        } else {
            threadsState.loadedManager
        }
    }

    LaunchedEffect(hubGen, expanded, activeManager) {
        if (expanded) {
            actions.onRefresh(true, hubGen)
        }
    }

    val activeThreads = remember(
        state.sessions,
        threadsState,
        state.mainAssistantSessionId,
        activeManager,
    ) {
        SpatialAssistantThreadsModel.activeThreads(
            sessions = state.sessions,
            threadsState = threadsState,
            fallbackMainId = state.mainAssistantSessionId,
            activeManager = activeManager,
        )
    }
    val groupCounts = remember(activeThreads, threadsState.groups) {
        SpatialAssistantThreadsModel.threadCountsByGroup(activeThreads, threadsState.groups)
    }

    val summary = when {
        threadsState.loading && !threadsState.loaded -> stringResource(R.string.spacepro_assistant_threads_loading)
        threadsState.groups.isNotEmpty() -> stringResource(
            R.string.spacepro_assistant_threads_summary_with_groups,
            activeThreads.size,
            threadsState.groups.size,
        )
        activeThreads.isNotEmpty() -> stringResource(
            R.string.spacepro_assistant_threads_summary_count,
            activeThreads.size,
        )
        else -> stringResource(R.string.spacepro_server_settings_tap_to_manage)
    }

    CollapsibleSettingsBlock(
        title = stringResource(R.string.spacepro_assistant_threads_title),
        summary = summary,
        expanded = expanded,
        onToggle = { expanded = !expanded },
    ) {
        Text(
            text = stringResource(R.string.spacepro_assistant_threads_desc),
            style = spatialMetaStyle(),
            color = PicoTheme.colorScheme.labelSecondary,
        )

        AssistantThreadsTabStrip(
            activeTab = activeTab,
            activeCount = activeThreads.size,
            archivedCount = threadsState.archivedSessions.size,
            groupsCount = threadsState.groups.size,
            busy = threadsState.busy,
            loading = threadsState.loading || threadsState.archivedLoading,
            onSelectTab = { activeTab = it },
            onRefresh = { actions.onRefresh(true, hubGen) },
        )

        if (threadsState.hasFeedback) {
            AssistantThreadsFeedbackBanner(
                threadsState = threadsState,
                onDismiss = { actions.onDismissFeedback(hubGen) },
            )
        }

        when (activeTab) {
            SpatialAssistantThreadsTab.Active -> ActiveThreadsTabBody(
                hubGen = hubGen,
                threadsState = threadsState,
                fallbackMainId = state.mainAssistantSessionId,
                activeThreads = activeThreads,
                actions = actions,
            )
            SpatialAssistantThreadsTab.Archived -> ArchivedThreadsTabBody(
                hubGen = hubGen,
                threadsState = threadsState,
                fallbackMainId = state.mainAssistantSessionId,
                actions = actions,
            )
            SpatialAssistantThreadsTab.Groups -> GroupsTabBody(
                hubGen = hubGen,
                threadsState = threadsState,
                groupCounts = groupCounts,
                actions = actions,
            )
        }
    }
}

@OptIn(ExperimentalLayoutApi::class)
@Composable
private fun AssistantThreadsTabStrip(
    activeTab: SpatialAssistantThreadsTab,
    activeCount: Int,
    archivedCount: Int,
    groupsCount: Int,
    busy: Boolean,
    loading: Boolean,
    onSelectTab: (SpatialAssistantThreadsTab) -> Unit,
    onRefresh: () -> Unit,
) {
    val palette = LocalSpatialPalette.current
    Row(
        modifier = Modifier.fillMaxWidth(),
        verticalAlignment = Alignment.CenterVertically,
        horizontalArrangement = Arrangement.spacedBy(8.dp),
    ) {
        FlowRow(
            modifier = Modifier
                .weight(1f)
                .selectableGroup(),
            horizontalArrangement = Arrangement.spacedBy(6.dp),
            verticalArrangement = Arrangement.spacedBy(6.dp),
        ) {
            listOf(
                SpatialAssistantThreadsTab.Active to stringResource(R.string.spacepro_assistant_threads_tab_active, activeCount),
                SpatialAssistantThreadsTab.Archived to stringResource(R.string.spacepro_assistant_threads_tab_archived, archivedCount),
                SpatialAssistantThreadsTab.Groups to stringResource(R.string.spacepro_assistant_threads_tab_groups, groupsCount),
            ).forEach { (tab, label) ->
                val selected = activeTab == tab
                Box(
                    modifier = Modifier
                        .defaultMinSize(minHeight = SpatialTokens.HitMin)
                        .clip(RoundedCornerShape(SpatialTokens.PillRadius))
                        .background(if (selected) palette.accentFill else palette.controlFill)
                        .border(
                            width = 1.dp,
                            color = if (selected) palette.accent else palette.subtleBorder,
                            shape = RoundedCornerShape(SpatialTokens.PillRadius),
                        )
                        .selectable(
                            selected = selected,
                            role = Role.Tab,
                            onClick = { onSelectTab(tab) },
                        )
                        .padding(horizontal = 14.dp, vertical = 8.dp),
                    contentAlignment = Alignment.Center,
                ) {
                    Text(
                        text = label,
                        style = spatialMetaStyle(),
                        color = if (selected) palette.onAccent else palette.primaryInk,
                        maxLines = 1,
                    )
                }
            }
        }
        Button(
            onClick = onRefresh,
            enabled = !busy && !loading,
            size = ButtonDefaults.Regular,
            modifier = Modifier.spatialHitTarget(),
            colors = ButtonDefaults.buttonColors(
                containerColor = palette.controlFill,
                contentColor = palette.primaryInk,
            ),
        ) {
            Text(
                text = stringResource(R.string.spacepro_workbench_refresh),
                style = spatialMetaStyle(),
                maxLines = 1,
            )
        }
    }
}

@Composable
private fun AssistantThreadsFeedbackBanner(
    threadsState: SpatialAssistantThreadsState,
    onDismiss: () -> Unit,
) {
    val palette = LocalSpatialPalette.current
    val isError = threadsState.feedbackErrorKind != null
    val headline = when {
        threadsState.feedbackErrorKind != null -> localizedThreadError(threadsState.feedbackErrorKind)
        threadsState.feedbackKind != null -> localizedThreadNotice(threadsState.feedbackKind)
        else -> return
    }
    val detail = threadsState.feedbackDetail?.takeIf(String::isNotBlank)
    Row(
        modifier = Modifier
            .fillMaxWidth()
            .clip(RoundedCornerShape(SpatialTokens.ControlRadius))
            .background(if (isError) palette.dangerContainer else palette.controlFill)
            .border(
                width = 1.dp,
                color = if (isError) palette.dangerAccent.copy(alpha = 0.4f) else palette.subtleBorder,
                shape = RoundedCornerShape(SpatialTokens.ControlRadius),
            )
            .padding(horizontal = 12.dp, vertical = 10.dp),
        verticalAlignment = Alignment.CenterVertically,
        horizontalArrangement = Arrangement.spacedBy(10.dp),
    ) {
        Column(modifier = Modifier.weight(1f), verticalArrangement = Arrangement.spacedBy(2.dp)) {
            Text(
                text = headline,
                style = spatialMetaStyle(),
                color = if (isError) palette.dangerAccent else palette.positiveText,
            )
            if (isError && detail != null) {
                Text(
                    text = detail,
                    style = spatialMetaStyle(),
                    color = PicoTheme.colorScheme.labelSecondary,
                    maxLines = 2,
                    overflow = TextOverflow.Ellipsis,
                )
            }
        }
        Button(
            onClick = onDismiss,
            size = ButtonDefaults.Regular,
            modifier = Modifier.spatialHitTarget(),
            colors = ButtonDefaults.buttonColors(
                containerColor = palette.readingInset,
                contentColor = palette.primaryInk,
            ),
        ) {
            Text(
                text = stringResource(R.string.spacepro_close),
                style = spatialMetaStyle(),
                maxLines = 1,
            )
        }
    }
}

@Composable
private fun ActiveThreadsTabBody(
    hubGen: Long,
    threadsState: SpatialAssistantThreadsState,
    fallbackMainId: String?,
    activeThreads: List<Session>,
    actions: AssistantThreadsActions,
) {
    val effectiveMainId = SpatialAssistantThreadsModel.effectiveMainId(threadsState, fallbackMainId)
    var renamingKey by remember(hubGen) { mutableStateOf<SessionKey?>(null) }
    var renameDraft by remember(hubGen) { mutableStateOf("") }
    var confirmingDeleteKey by remember(hubGen) { mutableStateOf<SessionKey?>(null) }
    var confirmingMainAction by remember(hubGen, effectiveMainId) { mutableStateOf<MainThreadConfirmKind?>(null) }
    val controlsBusy = threadsState.busy || threadsState.loading

    LaunchedEffect(activeThreads) {
        val keys = activeThreads.mapTo(HashSet()) { it.key }
        if (renamingKey != null && renamingKey !in keys) {
            renamingKey = null
            renameDraft = ""
        }
        if (confirmingDeleteKey != null && confirmingDeleteKey !in keys) {
            confirmingDeleteKey = null
        }
    }

    if (threadsState.loading && activeThreads.isEmpty()) {
        Text(
            text = stringResource(R.string.spacepro_assistant_threads_loading),
            style = spatialMetaStyle(),
            color = PicoTheme.colorScheme.labelSecondary,
        )
        return
    }
    if (activeThreads.isEmpty()) {
        Text(
            text = stringResource(R.string.spacepro_assistant_threads_empty_active),
            style = spatialMetaStyle(),
            color = PicoTheme.colorScheme.labelSecondary,
        )
        return
    }

    Column(
        modifier = Modifier.fillMaxWidth(),
        verticalArrangement = Arrangement.spacedBy(SpatialTokens.GapMin),
    ) {
        activeThreads.forEach { session ->
            val isMain = SpatialAssistantThreadsModel.isMainThread(session, threadsState, fallbackMainId)
            val isPinned = SpatialAssistantThreadsModel.isPinnedThread(session, threadsState)
            val isLeader = SpatialAssistantThreadsModel.isLeaderThread(session, threadsState)
            val assignedGroup = SpatialAssistantThreadsModel.groupForSession(session, threadsState.groups)
            ActiveThreadCard(
                session = session,
                isMain = isMain,
                isPinned = isPinned,
                isLeader = isLeader,
                assignedGroup = assignedGroup,
                groups = threadsState.groups,
                groupsSupported = threadsState.groupsSupported,
                canPin = SpatialAssistantThreadsModel.canPinThread(session, threadsState, fallbackMainId),
                canArchive = SpatialAssistantThreadsModel.canArchiveThread(session, threadsState, fallbackMainId),
                canDelete = SpatialAssistantThreadsModel.canDeleteThread(session, threadsState, fallbackMainId),
                canCompact = SpatialAssistantThreadsModel.canCompactThread(session),
                busy = controlsBusy,
                isRenaming = renamingKey == session.key,
                renameDraft = if (renamingKey == session.key) renameDraft else "",
                isConfirmingDelete = confirmingDeleteKey == session.key,
                confirmingMainAction = if (isMain) confirmingMainAction else null,
                onOpen = { actions.onOpenThread(session.key, hubGen) },
                onStartRename = {
                    confirmingDeleteKey = null
                    confirmingMainAction = null
                    renamingKey = session.key
                    renameDraft = session.title.ifBlank { session.sessionId }
                },
                onRenameDraftChange = { renameDraft = it },
                onSubmitRename = {
                    val trimmed = renameDraft.trim()
                    if (trimmed.isNotEmpty()) {
                        actions.onRenameThread(session.key, trimmed, hubGen)
                        renamingKey = null
                        renameDraft = ""
                    }
                },
                onCancelRename = {
                    renamingKey = null
                    renameDraft = ""
                },
                onTogglePin = { actions.onTogglePin(session.key, hubGen) },
                onCompact = { actions.onCompactThread(session.key, hubGen) },
                onArchive = { actions.onArchiveThread(session.key, hubGen) },
                onRequestDelete = {
                    renamingKey = null
                    confirmingMainAction = null
                    confirmingDeleteKey = session.key
                },
                onConfirmDelete = {
                    confirmingDeleteKey = null
                    actions.onDeleteThread(session.key, hubGen)
                },
                onCancelDelete = { confirmingDeleteKey = null },
                onRequestMainAction = { kind ->
                    renamingKey = null
                    confirmingDeleteKey = null
                    confirmingMainAction = kind
                },
                onConfirmMainAction = { kind ->
                    confirmingMainAction = null
                    when (kind) {
                        MainThreadConfirmKind.NewCarrySummary -> actions.onStartNewMain(true, hubGen)
                        MainThreadConfirmKind.NewFresh -> actions.onStartNewMain(false, hubGen)
                        MainThreadConfirmKind.ClearContext -> actions.onClearMain(hubGen)
                    }
                },
                onCancelMainAction = { confirmingMainAction = null },
                onSelectGroup = { groupTag -> actions.onSetThreadGroup(session.key, groupTag, hubGen) },
            )
        }
    }
}

@OptIn(ExperimentalLayoutApi::class)
@Composable
private fun ActiveThreadCard(
    session: Session,
    isMain: Boolean,
    isPinned: Boolean,
    isLeader: Boolean,
    assignedGroup: ConversationGroup?,
    groups: List<ConversationGroup>,
    groupsSupported: Boolean,
    canPin: Boolean,
    canArchive: Boolean,
    canDelete: Boolean,
    canCompact: Boolean,
    busy: Boolean,
    isRenaming: Boolean,
    renameDraft: String,
    isConfirmingDelete: Boolean,
    confirmingMainAction: MainThreadConfirmKind?,
    onOpen: () -> Unit,
    onStartRename: () -> Unit,
    onRenameDraftChange: (String) -> Unit,
    onSubmitRename: () -> Unit,
    onCancelRename: () -> Unit,
    onTogglePin: () -> Unit,
    onCompact: () -> Unit,
    onArchive: () -> Unit,
    onRequestDelete: () -> Unit,
    onConfirmDelete: () -> Unit,
    onCancelDelete: () -> Unit,
    onRequestMainAction: (MainThreadConfirmKind) -> Unit,
    onConfirmMainAction: (MainThreadConfirmKind) -> Unit,
    onCancelMainAction: () -> Unit,
    onSelectGroup: (String) -> Unit,
) {
    val palette = LocalSpatialPalette.current
    val titleText = session.title.ifBlank {
        if (isMain) stringResource(R.string.spacepro_assistant_threads_main_fallback_title) else session.sessionId
    }
    val updatedLabel = remember(session.updatedAt) {
        SpatialTranscriptActionsModel.formatDisplayTimestamp(session.updatedAt)
    }

    Column(
        modifier = Modifier
            .fillMaxWidth()
            .clip(RoundedCornerShape(SpatialTokens.ControlRadius))
            .background(palette.controlFill)
            .border(
                width = 1.dp,
                color = if (isMain) palette.accent.copy(alpha = 0.45f) else palette.subtleBorder,
                shape = RoundedCornerShape(SpatialTokens.ControlRadius),
            )
            .padding(horizontal = 12.dp, vertical = 10.dp),
        verticalArrangement = Arrangement.spacedBy(8.dp),
    ) {
        Row(
            modifier = Modifier.fillMaxWidth(),
            verticalAlignment = Alignment.CenterVertically,
            horizontalArrangement = Arrangement.spacedBy(8.dp),
        ) {
            Column(modifier = Modifier.weight(1f), verticalArrangement = Arrangement.spacedBy(4.dp)) {
                Text(
                    text = titleText,
                    style = spatialBodyStyle(),
                    color = PicoTheme.colorScheme.labelPrimary,
                    maxLines = 1,
                    overflow = TextOverflow.Ellipsis,
                )
                FlowRow(
                    horizontalArrangement = Arrangement.spacedBy(6.dp),
                    verticalArrangement = Arrangement.spacedBy(4.dp),
                ) {
                    if (isMain) {
                        ThreadBadgePill(
                            text = stringResource(R.string.spacepro_assistant_threads_badge_main),
                            containerColor = palette.accentFill.copy(alpha = 0.16f),
                            contentColor = palette.strongAccentInk,
                        )
                    }
                    if (isPinned) {
                        ThreadBadgePill(
                            text = stringResource(R.string.spacepro_assistant_threads_badge_pinned),
                            containerColor = palette.readingInset,
                            contentColor = palette.primaryInk,
                        )
                    }
                    if (isLeader) {
                        ThreadBadgePill(
                            text = stringResource(R.string.spacepro_assistant_threads_badge_leader),
                            containerColor = palette.readingInset,
                            contentColor = palette.secondaryInk,
                        )
                    }
                    if (assignedGroup != null) {
                        GroupBadgePill(group = assignedGroup)
                    }
                    if (session.compaction?.running == true) {
                        ThreadBadgePill(
                            text = stringResource(R.string.spacepro_assistant_threads_badge_compacting),
                            containerColor = palette.cautionContainer,
                            contentColor = palette.cautionText,
                        )
                    }
                    if (!updatedLabel.isNullOrBlank()) {
                        Text(
                            text = updatedLabel,
                            style = spatialMetaStyle(),
                            color = PicoTheme.colorScheme.labelTertiary,
                            maxLines = 1,
                        )
                    }
                }
            }
            if (!isConfirmingDelete && confirmingMainAction == null) {
                Button(
                    onClick = onOpen,
                    enabled = !busy,
                    size = ButtonDefaults.Regular,
                    modifier = Modifier.spatialHitTarget(),
                    colors = ButtonDefaults.buttonColors(
                        containerColor = palette.readingInset,
                        contentColor = if (!busy) palette.strongAccentInk else palette.secondaryInk,
                    ),
                ) {
                    Text(
                        text = stringResource(R.string.spacepro_assistant_threads_open),
                        style = spatialMetaStyle(),
                        maxLines = 1,
                    )
                }
            }
        }

        if (isRenaming) {
            Column(
                modifier = Modifier.fillMaxWidth(),
                verticalArrangement = Arrangement.spacedBy(8.dp),
            ) {
                TextField(
                    value = renameDraft,
                    onValueChange = onRenameDraftChange,
                    modifier = Modifier.fillMaxWidth(),
                    singleLine = true,
                    placeholder = {
                        Text(
                            text = stringResource(R.string.spacepro_assistant_threads_rename_hint),
                            style = spatialMetaStyle(),
                            color = PicoTheme.colorScheme.labelTertiary,
                        )
                    },
                )
                Row(
                    modifier = Modifier.fillMaxWidth(),
                    horizontalArrangement = Arrangement.spacedBy(8.dp),
                    verticalAlignment = Alignment.CenterVertically,
                ) {
                    val canSaveRename = !busy && renameDraft.trim().isNotEmpty()
                    Button(
                        onClick = onSubmitRename,
                        enabled = canSaveRename,
                        size = ButtonDefaults.Regular,
                        modifier = Modifier.spatialHitTarget(),
                        colors = ButtonDefaults.buttonColors(
                            containerColor = if (canSaveRename) palette.accentFill else palette.readingInset,
                            contentColor = if (canSaveRename) palette.onAccent else palette.secondaryInk,
                        ),
                    ) {
                        Text(
                            text = stringResource(R.string.spacepro_agent_rename_save),
                            style = spatialMetaStyle(),
                            maxLines = 1,
                        )
                    }
                    Button(
                        onClick = onCancelRename,
                        size = ButtonDefaults.Regular,
                        modifier = Modifier.spatialHitTarget(),
                        colors = ButtonDefaults.buttonColors(
                            containerColor = palette.readingInset,
                            contentColor = palette.primaryInk,
                        ),
                    ) {
                        Text(
                            text = stringResource(R.string.spacepro_cancel),
                            style = spatialMetaStyle(),
                            maxLines = 1,
                        )
                    }
                }
            }
        } else if (isConfirmingDelete) {
            InlineDestructiveConfirmRow(
                prompt = stringResource(R.string.spacepro_assistant_threads_delete_confirm_prompt),
                confirmLabel = stringResource(R.string.spacepro_assistant_threads_delete_confirm_action),
                busy = busy,
                onConfirm = onConfirmDelete,
                onCancel = onCancelDelete,
            )
        } else if (confirmingMainAction != null) {
            val (promptRes, actionRes) = when (confirmingMainAction) {
                MainThreadConfirmKind.NewCarrySummary ->
                    R.string.spacepro_assistant_threads_new_main_summary_confirm to R.string.spacepro_assistant_threads_new_main_confirm_action
                MainThreadConfirmKind.NewFresh ->
                    R.string.spacepro_assistant_threads_new_main_fresh_confirm to R.string.spacepro_assistant_threads_new_main_confirm_action
                MainThreadConfirmKind.ClearContext ->
                    R.string.spacepro_assistant_threads_clear_main_confirm to R.string.spacepro_assistant_threads_clear_main_confirm_action
            }
            InlineDestructiveConfirmRow(
                prompt = stringResource(promptRes),
                confirmLabel = stringResource(actionRes),
                busy = busy,
                onConfirm = { onConfirmMainAction(confirmingMainAction) },
                onCancel = onCancelMainAction,
            )
        } else {
            FlowRow(
                horizontalArrangement = Arrangement.spacedBy(8.dp),
                verticalArrangement = Arrangement.spacedBy(6.dp),
            ) {
                Button(
                    onClick = onStartRename,
                    enabled = !busy,
                    size = ButtonDefaults.Regular,
                    modifier = Modifier.spatialHitTarget(),
                    colors = ButtonDefaults.buttonColors(
                        containerColor = palette.readingInset,
                        contentColor = palette.primaryInk,
                    ),
                ) {
                    Text(
                        text = stringResource(R.string.spacepro_assistant_threads_rename),
                        style = spatialMetaStyle(),
                        maxLines = 1,
                    )
                }
                if (canPin) {
                    Button(
                        onClick = onTogglePin,
                        enabled = !busy,
                        size = ButtonDefaults.Regular,
                        modifier = Modifier.spatialHitTarget(),
                        colors = ButtonDefaults.buttonColors(
                            containerColor = palette.readingInset,
                            contentColor = palette.primaryInk,
                        ),
                    ) {
                        Text(
                            text = stringResource(
                                if (isPinned) R.string.spacepro_assistant_threads_unpin else R.string.spacepro_assistant_threads_pin,
                            ),
                            style = spatialMetaStyle(),
                            maxLines = 1,
                        )
                    }
                }
                if (canCompact) {
                    Button(
                        onClick = onCompact,
                        enabled = !busy,
                        size = ButtonDefaults.Regular,
                        modifier = Modifier.spatialHitTarget(),
                        colors = ButtonDefaults.buttonColors(
                            containerColor = palette.readingInset,
                            contentColor = palette.primaryInk,
                        ),
                    ) {
                        Text(
                            text = stringResource(R.string.spacepro_assistant_threads_compact),
                            style = spatialMetaStyle(),
                            maxLines = 1,
                        )
                    }
                }
                if (isMain) {
                    Button(
                        onClick = { onRequestMainAction(MainThreadConfirmKind.NewCarrySummary) },
                        enabled = !busy,
                        size = ButtonDefaults.Regular,
                        modifier = Modifier.spatialHitTarget(),
                        colors = ButtonDefaults.buttonColors(
                            containerColor = palette.readingInset,
                            contentColor = palette.primaryInk,
                        ),
                    ) {
                        Text(
                            text = stringResource(R.string.spacepro_assistant_threads_new_main_summary),
                            style = spatialMetaStyle(),
                            maxLines = 1,
                        )
                    }
                    Button(
                        onClick = { onRequestMainAction(MainThreadConfirmKind.NewFresh) },
                        enabled = !busy,
                        size = ButtonDefaults.Regular,
                        modifier = Modifier.spatialHitTarget(),
                        colors = ButtonDefaults.buttonColors(
                            containerColor = palette.readingInset,
                            contentColor = palette.primaryInk,
                        ),
                    ) {
                        Text(
                            text = stringResource(R.string.spacepro_assistant_threads_new_main_fresh),
                            style = spatialMetaStyle(),
                            maxLines = 1,
                        )
                    }
                    Button(
                        onClick = { onRequestMainAction(MainThreadConfirmKind.ClearContext) },
                        enabled = !busy,
                        size = ButtonDefaults.Regular,
                        modifier = Modifier.spatialHitTarget(),
                        colors = ButtonDefaults.buttonColors(
                            containerColor = palette.dangerContainer,
                            contentColor = palette.dangerAccent,
                        ),
                    ) {
                        Text(
                            text = stringResource(R.string.spacepro_assistant_threads_clear_main),
                            style = spatialMetaStyle(),
                            maxLines = 1,
                        )
                    }
                }
                if (canArchive) {
                    Button(
                        onClick = onArchive,
                        enabled = !busy,
                        size = ButtonDefaults.Regular,
                        modifier = Modifier.spatialHitTarget(),
                        colors = ButtonDefaults.buttonColors(
                            containerColor = palette.readingInset,
                            contentColor = palette.primaryInk,
                        ),
                    ) {
                        Text(
                            text = stringResource(R.string.spacepro_assistant_threads_archive),
                            style = spatialMetaStyle(),
                            maxLines = 1,
                        )
                    }
                }
                if (canDelete) {
                    Button(
                        onClick = onRequestDelete,
                        enabled = !busy,
                        size = ButtonDefaults.Regular,
                        modifier = Modifier.spatialHitTarget(),
                        colors = ButtonDefaults.buttonColors(
                            containerColor = palette.dangerContainer,
                            contentColor = palette.dangerAccent,
                        ),
                    ) {
                        Text(
                            text = stringResource(R.string.spacepro_assistant_threads_delete),
                            style = spatialMetaStyle(),
                            maxLines = 1,
                        )
                    }
                }
            }

            if (!isMain && groupsSupported && groups.isNotEmpty()) {
                FlowRow(
                    horizontalArrangement = Arrangement.spacedBy(6.dp),
                    verticalArrangement = Arrangement.spacedBy(6.dp),
                ) {
                    GroupAssignChip(
                        label = stringResource(R.string.spacepro_assistant_threads_ungrouped),
                        dotColor = null,
                        selected = assignedGroup == null,
                        enabled = !busy,
                        onClick = { if (assignedGroup != null) onSelectGroup("") },
                    )
                    groups.forEach { group ->
                        val isSelected = assignedGroup?.tag == group.tag
                        GroupAssignChip(
                            label = group.tag,
                            dotColor = resolveConversationGroupColor(group.color, palette.isDark),
                            selected = isSelected,
                            enabled = !busy,
                            onClick = { if (!isSelected) onSelectGroup(group.tag) },
                        )
                    }
                }
            }
        }
    }
}

@Composable
private fun ArchivedThreadsTabBody(
    hubGen: Long,
    threadsState: SpatialAssistantThreadsState,
    fallbackMainId: String?,
    actions: AssistantThreadsActions,
) {
    val palette = LocalSpatialPalette.current
    val controlsBusy = threadsState.busy || threadsState.loading
    var confirmingDeleteKey by remember(hubGen) { mutableStateOf<SessionKey?>(null) }

    LaunchedEffect(threadsState.archivedSessions) {
        val keys = threadsState.archivedSessions.mapTo(HashSet()) { it.key }
        if (confirmingDeleteKey != null && confirmingDeleteKey !in keys) {
            confirmingDeleteKey = null
        }
    }

    if (!threadsState.archivedSupported) {
        Text(
            text = stringResource(R.string.spacepro_assistant_threads_archived_unsupported),
            style = spatialMetaStyle(),
            color = PicoTheme.colorScheme.labelSecondary,
        )
        return
    }
    if (threadsState.archivedLoading && !threadsState.archivedLoaded) {
        Text(
            text = stringResource(R.string.spacepro_assistant_threads_loading),
            style = spatialMetaStyle(),
            color = PicoTheme.colorScheme.labelSecondary,
        )
        return
    }
    if (threadsState.archivedSessions.isEmpty()) {
        Text(
            text = stringResource(R.string.spacepro_assistant_threads_empty_archived),
            style = spatialMetaStyle(),
            color = PicoTheme.colorScheme.labelSecondary,
        )
        return
    }

    Column(
        modifier = Modifier.fillMaxWidth(),
        verticalArrangement = Arrangement.spacedBy(SpatialTokens.GapMin),
    ) {
        threadsState.archivedSessions.forEach { session ->
            val confirming = confirmingDeleteKey == session.key
            val canDelete = SpatialAssistantThreadsModel.canDeleteThread(session, threadsState, fallbackMainId)
            val timestamp = remember(session.archiveChangedAt, session.updatedAt) {
                SpatialTranscriptActionsModel.formatDisplayTimestamp(session.archiveChangedAt ?: session.updatedAt)
            }
            Column(
                modifier = Modifier
                    .fillMaxWidth()
                    .clip(RoundedCornerShape(SpatialTokens.ControlRadius))
                    .background(palette.controlFill)
                    .border(1.dp, palette.subtleBorder, RoundedCornerShape(SpatialTokens.ControlRadius))
                    .padding(horizontal = 12.dp, vertical = 10.dp),
                verticalArrangement = Arrangement.spacedBy(8.dp),
            ) {
                Row(
                    modifier = Modifier.fillMaxWidth(),
                    verticalAlignment = Alignment.CenterVertically,
                    horizontalArrangement = Arrangement.spacedBy(8.dp),
                ) {
                    Column(modifier = Modifier.weight(1f), verticalArrangement = Arrangement.spacedBy(2.dp)) {
                        Text(
                            text = session.title.ifBlank { session.sessionId },
                            style = spatialBodyStyle(),
                            color = PicoTheme.colorScheme.labelPrimary,
                            maxLines = 1,
                            overflow = TextOverflow.Ellipsis,
                        )
                        if (!timestamp.isNullOrBlank()) {
                            Text(
                                text = timestamp,
                                style = spatialMetaStyle(),
                                color = PicoTheme.colorScheme.labelTertiary,
                                maxLines = 1,
                            )
                        }
                    }
                    if (!confirming) {
                        val restoreEnabled = !controlsBusy
                        Box(
                            modifier = Modifier
                                .defaultMinSize(minHeight = SpatialTokens.HitMin)
                                .clip(RoundedCornerShape(SpatialTokens.PillRadius))
                                .background(if (restoreEnabled) palette.accentFill else palette.readingInset)
                                .border(
                                    width = 1.dp,
                                    color = if (restoreEnabled) palette.accent else palette.subtleBorder,
                                    shape = RoundedCornerShape(SpatialTokens.PillRadius),
                                )
                                .spatialAdaptiveHover(SpatialTokens.PillRadius)
                                .clickable(
                                    enabled = restoreEnabled,
                                    role = Role.Button,
                                    onClick = { actions.onUnarchiveThread(session.key, hubGen) },
                                )
                                .padding(horizontal = 16.dp, vertical = 10.dp),
                            contentAlignment = Alignment.Center,
                        ) {
                            Text(
                                text = stringResource(R.string.spacepro_assistant_threads_restore),
                                style = spatialMetaStyle(),
                                color = if (restoreEnabled) palette.onAccent else palette.secondaryInk,
                                maxLines = 1,
                            )
                        }
                        if (canDelete) {
                            Button(
                                onClick = { confirmingDeleteKey = session.key },
                                enabled = !controlsBusy,
                                size = ButtonDefaults.Regular,
                                modifier = Modifier.spatialHitTarget(),
                                colors = ButtonDefaults.buttonColors(
                                    containerColor = palette.dangerContainer,
                                    contentColor = palette.dangerAccent,
                                ),
                            ) {
                                Text(
                                    text = stringResource(R.string.spacepro_assistant_threads_delete),
                                    style = spatialMetaStyle(),
                                    maxLines = 1,
                                )
                            }
                        }
                    }
                }
                if (confirming && canDelete) {
                    InlineDestructiveConfirmRow(
                        prompt = stringResource(R.string.spacepro_assistant_threads_delete_confirm_prompt),
                        confirmLabel = stringResource(R.string.spacepro_assistant_threads_delete_confirm_action),
                        busy = controlsBusy,
                        onConfirm = {
                            confirmingDeleteKey = null
                            actions.onDeleteThread(session.key, hubGen)
                        },
                        onCancel = { confirmingDeleteKey = null },
                    )
                }
            }
        }
    }
}

@OptIn(ExperimentalLayoutApi::class)
@Composable
private fun GroupsTabBody(
    hubGen: Long,
    threadsState: SpatialAssistantThreadsState,
    groupCounts: Map<String, Int>,
    actions: AssistantThreadsActions,
) {
    val palette = LocalSpatialPalette.current
    val controlsBusy = threadsState.busy || threadsState.loading
    var renamingTag by remember(hubGen) { mutableStateOf<String?>(null) }
    var renameDraft by remember(hubGen) { mutableStateOf("") }
    var recoloringTag by remember(hubGen) { mutableStateOf<String?>(null) }
    var confirmingRemoveTag by remember(hubGen) { mutableStateOf<String?>(null) }
    var newGroupName by remember(hubGen) { mutableStateOf("") }
    var pickedNewColor by remember(hubGen) { mutableStateOf<String?>(null) }

    val displayGroups = if (threadsState.groupsEditable) threadsState.expectedGroups else threadsState.groups

    LaunchedEffect(threadsState.feedbackNonce, threadsState.feedbackKind) {
        if (threadsState.feedbackKind == SpatialAssistantThreadsNoticeKind.GroupCreated) {
            newGroupName = ""
            pickedNewColor = null
        }
    }

    LaunchedEffect(displayGroups) {
        val tags = displayGroups.mapTo(HashSet()) { it.tag }
        if (renamingTag != null && renamingTag !in tags) {
            renamingTag = null
            renameDraft = ""
        }
        if (recoloringTag != null && recoloringTag !in tags) recoloringTag = null
        if (confirmingRemoveTag != null && confirmingRemoveTag !in tags) confirmingRemoveTag = null
    }

    if (!threadsState.groupsSupported && displayGroups.isEmpty()) {
        Text(
            text = stringResource(R.string.spacepro_assistant_threads_groups_unsupported),
            style = spatialMetaStyle(),
            color = PicoTheme.colorScheme.labelSecondary,
        )
        return
    }

    Column(
        modifier = Modifier.fillMaxWidth(),
        verticalArrangement = Arrangement.spacedBy(SpatialTokens.GapMin),
    ) {
        if (displayGroups.isEmpty()) {
            Text(
                text = stringResource(R.string.spacepro_assistant_threads_groups_empty),
                style = spatialMetaStyle(),
                color = PicoTheme.colorScheme.labelSecondary,
            )
        } else {
            displayGroups.forEachIndexed { idx, group ->
                val count = groupCounts[group.tag.trim()] ?: groupCounts[group.tag] ?: 0
                val isRenaming = renamingTag == group.tag
                val isRecoloring = recoloringTag == group.tag
                val isConfirmingRemove = confirmingRemoveTag == group.tag
                Column(
                    modifier = Modifier
                        .fillMaxWidth()
                        .clip(RoundedCornerShape(SpatialTokens.ControlRadius))
                        .background(palette.controlFill)
                        .border(1.dp, palette.subtleBorder, RoundedCornerShape(SpatialTokens.ControlRadius))
                        .padding(horizontal = 12.dp, vertical = 10.dp),
                    verticalArrangement = Arrangement.spacedBy(8.dp),
                ) {
                    Row(
                        modifier = Modifier.fillMaxWidth(),
                        verticalAlignment = Alignment.CenterVertically,
                        horizontalArrangement = Arrangement.spacedBy(10.dp),
                    ) {
                        Box(
                            modifier = Modifier
                                .size(12.dp)
                                .clip(CircleShape)
                                .background(resolveConversationGroupColor(group.color, palette.isDark)),
                        )
                        Text(
                            text = group.tag,
                            style = spatialBodyStyle(),
                            color = PicoTheme.colorScheme.labelPrimary,
                            modifier = Modifier.weight(1f),
                            maxLines = 1,
                            overflow = TextOverflow.Ellipsis,
                        )
                        ThreadBadgePill(
                            text = stringResource(R.string.spacepro_assistant_threads_group_member_count, count),
                            containerColor = palette.readingInset,
                            contentColor = palette.secondaryInk,
                        )
                    }

                    if (threadsState.groupsEditable) {
                        if (isRenaming) {
                            TextField(
                                value = renameDraft,
                                onValueChange = { renameDraft = it },
                                modifier = Modifier.fillMaxWidth(),
                                singleLine = true,
                                placeholder = {
                                    Text(
                                        text = stringResource(R.string.spacepro_assistant_threads_group_name_hint),
                                        style = spatialMetaStyle(),
                                        color = PicoTheme.colorScheme.labelTertiary,
                                    )
                                },
                            )
                            Row(horizontalArrangement = Arrangement.spacedBy(8.dp)) {
                                val canSaveGroupRename = !controlsBusy &&
                                    renameDraft.trim().isNotEmpty() &&
                                    renameDraft.trim() != group.tag
                                Button(
                                    onClick = {
                                        val trimmed = renameDraft.trim()
                                        if (trimmed.isNotEmpty() && trimmed != group.tag) {
                                            actions.onRenameGroup(group.tag, trimmed, hubGen)
                                            renamingTag = null
                                            renameDraft = ""
                                        }
                                    },
                                    enabled = canSaveGroupRename,
                                    size = ButtonDefaults.Regular,
                                    modifier = Modifier.spatialHitTarget(),
                                    colors = ButtonDefaults.buttonColors(
                                        containerColor = if (canSaveGroupRename) palette.accentFill else palette.readingInset,
                                        contentColor = if (canSaveGroupRename) palette.onAccent else palette.secondaryInk,
                                    ),
                                ) {
                                    Text(text = stringResource(R.string.spacepro_agent_rename_save), style = spatialMetaStyle(), maxLines = 1)
                                }
                                Button(
                                    onClick = {
                                        renamingTag = null
                                        renameDraft = ""
                                    },
                                    size = ButtonDefaults.Regular,
                                    modifier = Modifier.spatialHitTarget(),
                                    colors = ButtonDefaults.buttonColors(
                                        containerColor = palette.readingInset,
                                        contentColor = palette.primaryInk,
                                    ),
                                ) {
                                    Text(text = stringResource(R.string.spacepro_cancel), style = spatialMetaStyle(), maxLines = 1)
                                }
                            }
                        } else if (isConfirmingRemove) {
                            InlineDestructiveConfirmRow(
                                prompt = stringResource(R.string.spacepro_assistant_threads_group_remove_confirm),
                                confirmLabel = stringResource(R.string.spacepro_assistant_threads_group_remove_action),
                                busy = controlsBusy,
                                onConfirm = {
                                    confirmingRemoveTag = null
                                    actions.onDeleteGroup(group.tag, hubGen)
                                },
                                onCancel = { confirmingRemoveTag = null },
                            )
                        } else {
                            FlowRow(
                                horizontalArrangement = Arrangement.spacedBy(8.dp),
                                verticalArrangement = Arrangement.spacedBy(6.dp),
                            ) {
                                Button(
                                    onClick = { actions.onReorderGroup(group.tag, -1, hubGen) },
                                    enabled = !controlsBusy && idx > 0,
                                    size = ButtonDefaults.Regular,
                                    modifier = Modifier.spatialHitTarget(),
                                    colors = ButtonDefaults.buttonColors(
                                        containerColor = palette.readingInset,
                                        contentColor = palette.primaryInk,
                                    ),
                                ) {
                                    Text(
                                        text = stringResource(R.string.spacepro_assistant_threads_group_move_up),
                                        style = spatialMetaStyle(),
                                        maxLines = 1,
                                    )
                                }
                                Button(
                                    onClick = { actions.onReorderGroup(group.tag, +1, hubGen) },
                                    enabled = !controlsBusy && idx < displayGroups.lastIndex,
                                    size = ButtonDefaults.Regular,
                                    modifier = Modifier.spatialHitTarget(),
                                    colors = ButtonDefaults.buttonColors(
                                        containerColor = palette.readingInset,
                                        contentColor = palette.primaryInk,
                                    ),
                                ) {
                                    Text(
                                        text = stringResource(R.string.spacepro_assistant_threads_group_move_down),
                                        style = spatialMetaStyle(),
                                        maxLines = 1,
                                    )
                                }
                                Button(
                                    onClick = {
                                        recoloringTag = null
                                        confirmingRemoveTag = null
                                        renamingTag = group.tag
                                        renameDraft = group.tag
                                    },
                                    enabled = !controlsBusy,
                                    size = ButtonDefaults.Regular,
                                    modifier = Modifier.spatialHitTarget(),
                                    colors = ButtonDefaults.buttonColors(
                                        containerColor = palette.readingInset,
                                        contentColor = palette.primaryInk,
                                    ),
                                ) {
                                    Text(
                                        text = stringResource(R.string.spacepro_assistant_threads_rename),
                                        style = spatialMetaStyle(),
                                        maxLines = 1,
                                    )
                                }
                                Button(
                                    onClick = {
                                        renamingTag = null
                                        confirmingRemoveTag = null
                                        recoloringTag = if (isRecoloring) null else group.tag
                                    },
                                    enabled = !controlsBusy,
                                    size = ButtonDefaults.Regular,
                                    modifier = Modifier.spatialHitTarget(),
                                    colors = ButtonDefaults.buttonColors(
                                        containerColor = palette.readingInset,
                                        contentColor = palette.primaryInk,
                                    ),
                                ) {
                                    Text(
                                        text = stringResource(R.string.spacepro_assistant_threads_group_color),
                                        style = spatialMetaStyle(),
                                        maxLines = 1,
                                    )
                                }
                                Button(
                                    onClick = {
                                        renamingTag = null
                                        recoloringTag = null
                                        confirmingRemoveTag = group.tag
                                    },
                                    enabled = !controlsBusy,
                                    size = ButtonDefaults.Regular,
                                    modifier = Modifier.spatialHitTarget(),
                                    colors = ButtonDefaults.buttonColors(
                                        containerColor = palette.dangerContainer,
                                        contentColor = palette.dangerAccent,
                                    ),
                                ) {
                                    Text(
                                        text = stringResource(R.string.spacepro_assistant_threads_group_remove),
                                        style = spatialMetaStyle(),
                                        maxLines = 1,
                                    )
                                }
                            }
                            if (isRecoloring) {
                                GroupColorSwatchRow(
                                    selectedColor = group.color,
                                    enabled = !controlsBusy,
                                    onSelect = { colorName ->
                                        recoloringTag = null
                                        actions.onRecolorGroup(group.tag, colorName, hubGen)
                                    },
                                )
                            }
                        }
                    }
                }
            }
        }

        if (threadsState.groupsEditable) {
            val effectiveNewColor = pickedNewColor ?: nextConversationGroupColor(displayGroups)
            val canAddMore = displayGroups.size < CONVERSATION_GROUPS_MAX
            Column(
                modifier = Modifier
                    .fillMaxWidth()
                    .clip(RoundedCornerShape(SpatialTokens.ControlRadius))
                    .background(palette.controlFill)
                    .border(1.dp, palette.subtleBorder, RoundedCornerShape(SpatialTokens.ControlRadius))
                    .padding(horizontal = 12.dp, vertical = 10.dp),
                verticalArrangement = Arrangement.spacedBy(8.dp),
            ) {
                Text(
                    text = stringResource(R.string.spacepro_assistant_threads_group_create_title),
                    style = spatialBodyStyle(),
                    color = PicoTheme.colorScheme.labelPrimary,
                )
                TextField(
                    value = newGroupName,
                    onValueChange = { newGroupName = it },
                    modifier = Modifier.fillMaxWidth(),
                    singleLine = true,
                    enabled = !controlsBusy && canAddMore,
                    placeholder = {
                        Text(
                            text = stringResource(R.string.spacepro_assistant_threads_group_name_hint),
                            style = spatialMetaStyle(),
                            color = PicoTheme.colorScheme.labelTertiary,
                        )
                    },
                )
                GroupColorSwatchRow(
                    selectedColor = effectiveNewColor,
                    enabled = !controlsBusy && canAddMore,
                    onSelect = { pickedNewColor = it },
                )
                Row(
                    modifier = Modifier.fillMaxWidth(),
                    verticalAlignment = Alignment.CenterVertically,
                    horizontalArrangement = Arrangement.spacedBy(10.dp),
                ) {
                    val canCreateGroup = !controlsBusy && canAddMore && newGroupName.trim().isNotEmpty()
                    Button(
                        onClick = {
                            val trimmed = newGroupName.trim()
                            if (trimmed.isNotEmpty()) {
                                actions.onCreateGroup(trimmed, effectiveNewColor, hubGen)
                            }
                        },
                        enabled = canCreateGroup,
                        size = ButtonDefaults.Regular,
                        modifier = Modifier.spatialHitTarget(),
                        colors = ButtonDefaults.buttonColors(
                            containerColor = if (canCreateGroup) palette.accentFill else palette.readingInset,
                            contentColor = if (canCreateGroup) palette.onAccent else palette.secondaryInk,
                        ),
                    ) {
                        Text(
                            text = stringResource(R.string.spacepro_assistant_threads_group_create_action),
                            style = spatialMetaStyle(),
                            maxLines = 1,
                        )
                    }
                    if (!canAddMore) {
                        Text(
                            text = stringResource(R.string.spacepro_assistant_threads_err_group_limit),
                            style = spatialMetaStyle(),
                            color = PicoTheme.colorScheme.labelSecondary,
                        )
                    }
                }
            }
        } else {
            Text(
                text = stringResource(R.string.spacepro_assistant_threads_groups_readonly_hint),
                style = spatialMetaStyle(),
                color = PicoTheme.colorScheme.labelSecondary,
            )
        }
    }
}

@Composable
private fun InlineDestructiveConfirmRow(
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
            .background(palette.cautionContainer)
            .padding(horizontal = 10.dp, vertical = 8.dp),
        verticalArrangement = Arrangement.spacedBy(8.dp),
    ) {
        Text(
            text = prompt,
            style = spatialMetaStyle(),
            color = palette.cautionText,
        )
        Row(
            modifier = Modifier.fillMaxWidth(),
            verticalAlignment = Alignment.CenterVertically,
        ) {
            Button(
                onClick = onCancel,
                enabled = !busy,
                size = ButtonDefaults.Regular,
                modifier = Modifier.spatialHitTarget(),
                colors = ButtonDefaults.buttonColors(
                    containerColor = palette.readingInset,
                    contentColor = palette.primaryInk,
                ),
            ) {
                Text(
                    text = stringResource(R.string.spacepro_cancel),
                    style = spatialMetaStyle(),
                    maxLines = 1,
                )
            }
            Spacer(modifier = Modifier.width(SpatialTokens.DestructiveGap))
            Button(
                onClick = onConfirm,
                enabled = !busy,
                size = ButtonDefaults.Regular,
                modifier = Modifier.spatialHitTarget(),
                colors = ButtonDefaults.buttonColors(
                    containerColor = palette.dangerAccent,
                    contentColor = palette.onDangerAccent,
                ),
            ) {
                Text(
                    text = confirmLabel,
                    style = spatialMetaStyle(),
                    maxLines = 1,
                )
            }
        }
    }
}

@Composable
private fun ThreadBadgePill(
    text: String,
    containerColor: Color,
    contentColor: Color,
) {
    Box(
        modifier = Modifier
            .clip(RoundedCornerShape(SpatialTokens.PillRadius))
            .background(containerColor)
            .padding(horizontal = 8.dp, vertical = 2.dp),
    ) {
        Text(
            text = text,
            style = spatialMetaStyle(),
            color = contentColor,
            maxLines = 1,
        )
    }
}

@Composable
private fun GroupBadgePill(group: ConversationGroup) {
    val palette = LocalSpatialPalette.current
    val dotColor = resolveConversationGroupColor(group.color, palette.isDark)
    Row(
        modifier = Modifier
            .clip(RoundedCornerShape(SpatialTokens.PillRadius))
            .background(palette.readingInset)
            .padding(horizontal = 8.dp, vertical = 2.dp),
        verticalAlignment = Alignment.CenterVertically,
        horizontalArrangement = Arrangement.spacedBy(5.dp),
    ) {
        Box(
            modifier = Modifier
                .size(8.dp)
                .clip(CircleShape)
                .background(dotColor),
        )
        Text(
            text = group.tag,
            style = spatialMetaStyle(),
            color = palette.primaryInk,
            maxLines = 1,
            overflow = TextOverflow.Ellipsis,
        )
    }
}

@Composable
private fun GroupAssignChip(
    label: String,
    dotColor: Color?,
    selected: Boolean,
    enabled: Boolean,
    onClick: () -> Unit,
) {
    val palette = LocalSpatialPalette.current
    Row(
        modifier = Modifier
            .defaultMinSize(minHeight = SpatialTokens.HitMin)
            .clip(RoundedCornerShape(SpatialTokens.PillRadius))
            .background(if (selected) palette.accentFill.copy(alpha = 0.16f) else palette.readingInset)
            .border(
                width = 1.dp,
                color = if (selected) palette.accent else palette.subtleBorder,
                shape = RoundedCornerShape(SpatialTokens.PillRadius),
            )
            .clickable(enabled = enabled, role = Role.Button, onClick = onClick)
            .padding(horizontal = 10.dp, vertical = 6.dp),
        verticalAlignment = Alignment.CenterVertically,
        horizontalArrangement = Arrangement.spacedBy(6.dp),
    ) {
        if (dotColor != null) {
            Box(
                modifier = Modifier
                    .size(8.dp)
                    .clip(CircleShape)
                    .background(dotColor),
            )
        }
        Text(
            text = label,
            style = spatialMetaStyle(),
            color = if (selected) palette.strongAccentInk else palette.primaryInk,
            maxLines = 1,
        )
    }
}

@OptIn(ExperimentalLayoutApi::class)
@Composable
private fun GroupColorSwatchRow(
    selectedColor: String,
    enabled: Boolean,
    onSelect: (String) -> Unit,
) {
    val palette = LocalSpatialPalette.current
    FlowRow(
        horizontalArrangement = Arrangement.spacedBy(8.dp),
        verticalArrangement = Arrangement.spacedBy(8.dp),
    ) {
        ConversationGroupColors.forEach { colorName ->
            val selected = selectedColor.equals(colorName, ignoreCase = true)
            val swatch = resolveConversationGroupColor(colorName, palette.isDark)
            Box(
                modifier = Modifier
                    .size(SpatialTokens.HitMin)
                    .clip(CircleShape)
                    .background(if (selected) palette.accentFill.copy(alpha = 0.18f) else palette.readingInset)
                    .border(
                        width = if (selected) 2.dp else 1.dp,
                        color = if (selected) palette.accent else palette.subtleBorder,
                        shape = CircleShape,
                    )
                    .clickable(enabled = enabled, role = Role.Button) { onSelect(colorName) },
                contentAlignment = Alignment.Center,
            ) {
                Box(
                    modifier = Modifier
                        .size(18.dp)
                        .clip(CircleShape)
                        .background(swatch),
                )
            }
        }
    }
}

/** Semantic palette for the 8 canonical `ConversationGroupColors` (red is reserved strictly for errors). */
internal fun resolveConversationGroupColor(raw: String?, isDark: Boolean): Color = when (raw?.trim()?.lowercase()) {
    "blue" -> if (isDark) Color(0xFF60A5FA) else Color(0xFF2563EB)
    "green" -> if (isDark) Color(0xFF4ADE80) else Color(0xFF16A34A)
    "amber" -> if (isDark) Color(0xFFFBBF24) else Color(0xFFD97706)
    "orange" -> if (isDark) Color(0xFFFB923C) else Color(0xFFEA580C)
    "pink" -> if (isDark) Color(0xFFF472B6) else Color(0xFFDB2777)
    "purple" -> if (isDark) Color(0xFFC084FC) else Color(0xFF9333EA)
    "teal" -> if (isDark) Color(0xFF2DD4BF) else Color(0xFF0D9488)
    else -> if (isDark) Color(0xFF9CA3AF) else Color(0xFF6B7280)
}

@Composable
private fun localizedThreadNotice(kind: SpatialAssistantThreadsNoticeKind): String = when (kind) {
    SpatialAssistantThreadsNoticeKind.Renamed -> stringResource(R.string.spacepro_assistant_threads_notice_renamed)
    SpatialAssistantThreadsNoticeKind.Pinned -> stringResource(R.string.spacepro_assistant_threads_notice_pinned)
    SpatialAssistantThreadsNoticeKind.Unpinned -> stringResource(R.string.spacepro_assistant_threads_notice_unpinned)
    SpatialAssistantThreadsNoticeKind.Archived -> stringResource(R.string.spacepro_assistant_threads_notice_archived)
    SpatialAssistantThreadsNoticeKind.Unarchived -> stringResource(R.string.spacepro_assistant_threads_notice_unarchived)
    SpatialAssistantThreadsNoticeKind.Compacting -> stringResource(R.string.spacepro_assistant_threads_notice_compacting)
    SpatialAssistantThreadsNoticeKind.Deleted -> stringResource(R.string.spacepro_assistant_threads_notice_deleted)
    SpatialAssistantThreadsNoticeKind.StartedNewMain -> stringResource(R.string.spacepro_assistant_threads_notice_new_main)
    SpatialAssistantThreadsNoticeKind.ClearedMain -> stringResource(R.string.spacepro_assistant_threads_notice_cleared_main)
    SpatialAssistantThreadsNoticeKind.GroupUpdated -> stringResource(R.string.spacepro_assistant_threads_notice_group_updated)
    SpatialAssistantThreadsNoticeKind.GroupCreated -> stringResource(R.string.spacepro_assistant_threads_notice_group_created)
    SpatialAssistantThreadsNoticeKind.GroupRenamed -> stringResource(R.string.spacepro_assistant_threads_notice_group_renamed)
    SpatialAssistantThreadsNoticeKind.GroupReordered -> stringResource(R.string.spacepro_assistant_threads_notice_group_reordered)
    SpatialAssistantThreadsNoticeKind.GroupRecolored -> stringResource(R.string.spacepro_assistant_threads_notice_group_recolored)
    SpatialAssistantThreadsNoticeKind.GroupDeleted -> stringResource(R.string.spacepro_assistant_threads_notice_group_deleted)
}

@Composable
private fun localizedThreadError(kind: SpatialAssistantThreadsErrorKind): String = when (kind) {
    SpatialAssistantThreadsErrorKind.Busy -> stringResource(R.string.spacepro_assistant_threads_err_busy)
    SpatialAssistantThreadsErrorKind.Compacting -> stringResource(R.string.spacepro_assistant_threads_err_compacting)
    SpatialAssistantThreadsErrorKind.MainChanged -> stringResource(R.string.spacepro_assistant_threads_err_main_changed)
    SpatialAssistantThreadsErrorKind.Gone -> stringResource(R.string.spacepro_assistant_threads_err_gone)
    SpatialAssistantThreadsErrorKind.Unsupported -> stringResource(R.string.spacepro_assistant_threads_err_unsupported)
    SpatialAssistantThreadsErrorKind.Forbidden -> stringResource(R.string.spacepro_assistant_threads_err_forbidden)
    SpatialAssistantThreadsErrorKind.Conflict -> stringResource(R.string.spacepro_assistant_threads_err_conflict)
    SpatialAssistantThreadsErrorKind.NotFound -> stringResource(R.string.spacepro_assistant_threads_err_not_found)
    SpatialAssistantThreadsErrorKind.Unconfirmed -> stringResource(R.string.spacepro_assistant_threads_err_unconfirmed)
    SpatialAssistantThreadsErrorKind.GroupLimitReached -> stringResource(R.string.spacepro_assistant_threads_err_group_limit)
    SpatialAssistantThreadsErrorKind.TagsLimitReached -> stringResource(R.string.spacepro_assistant_threads_err_tags_limit)
    SpatialAssistantThreadsErrorKind.InvalidName -> stringResource(R.string.spacepro_assistant_threads_err_invalid_name)
    SpatialAssistantThreadsErrorKind.Refused -> stringResource(R.string.spacepro_assistant_threads_err_refused)
    SpatialAssistantThreadsErrorKind.Failed -> stringResource(R.string.spacepro_assistant_threads_err_failed)
}
