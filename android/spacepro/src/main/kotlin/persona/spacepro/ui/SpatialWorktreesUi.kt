package persona.spacepro.ui

import androidx.compose.foundation.background
import androidx.compose.foundation.border
import androidx.compose.foundation.selection.toggleable
import androidx.compose.foundation.layout.Arrangement
import androidx.compose.foundation.layout.Box
import androidx.compose.foundation.layout.Column
import androidx.compose.foundation.layout.ExperimentalLayoutApi
import androidx.compose.foundation.layout.FlowRow
import androidx.compose.foundation.layout.Row
import androidx.compose.foundation.layout.defaultMinSize
import androidx.compose.foundation.layout.fillMaxWidth
import androidx.compose.foundation.layout.padding
import androidx.compose.foundation.shape.RoundedCornerShape
import androidx.compose.foundation.text.BasicTextField
import androidx.compose.foundation.text.KeyboardOptions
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
import androidx.compose.ui.graphics.SolidColor
import androidx.compose.ui.res.pluralStringResource
import androidx.compose.ui.res.stringResource
import androidx.compose.ui.semantics.Role
import androidx.compose.ui.semantics.contentDescription
import androidx.compose.ui.semantics.disabled
import androidx.compose.ui.semantics.semantics
import androidx.compose.ui.semantics.stateDescription
import androidx.compose.ui.text.font.FontFamily
import androidx.compose.ui.text.font.FontWeight
import androidx.compose.ui.text.input.ImeAction
import androidx.compose.ui.text.style.TextOverflow
import androidx.compose.ui.unit.dp
import com.pico.spatial.ui.design.Button
import com.pico.spatial.ui.design.ButtonDefaults
import com.pico.spatial.ui.design.Text
import com.pico.spatial.ui.foundation.hover.spatialHoverEffect
import persona.core.contracts.Machine
import persona.core.contracts.api.AgentWorkspace
import persona.core.contracts.api.WorktreePrepare
import persona.spacepro.R
import persona.spacepro.state.SpatialUiState
import persona.spacepro.state.SpatialWorktreeAccess
import persona.spacepro.state.SpatialWorktreeBlockReason
import persona.spacepro.state.SpatialWorktreeCreatePhase
import persona.spacepro.state.SpatialWorktreeCreateSession
import persona.spacepro.state.SpatialWorktreeDraft
import persona.spacepro.state.SpatialWorktreeErrorKind
import persona.spacepro.state.SpatialWorktreeFeedback
import persona.spacepro.state.SpatialWorktreeGate
import persona.spacepro.state.SpatialWorktreeModel
import persona.spacepro.state.SpatialWorktreeMutationPhase
import persona.spacepro.state.SpatialWorktreeMutationSession
import persona.spacepro.state.SpatialWorktreeNoticeKind
import persona.spacepro.state.SpatialWorktreeTarget
import persona.spacepro.state.WorkspaceMode

/** Callbacks for Wave 31 Native Worktree Manager inside the Machines workbench. */
@Immutable
data class WorktreeManagerCallbacks(
    val onRefreshMachine: (machineId: String) -> Unit = {},
    val onDismissFeedback: (machineId: String) -> Unit = {},
    val onLaunchAgentInWorktree: (machineId: String, workspace: AgentWorkspace) -> Unit = { _, _ -> },
    val onOpenCreate: (SpatialWorktreeTarget) -> Unit = {},
    val onCloseCreate: () -> Unit = {},
    val onRetryPrepare: (sourceKey: String) -> Unit = {},
    val onUseBasicCreate: (sourceKey: String) -> Unit = {},
    val onUpdateCreateDraft: (sourceKey: String, (SpatialWorktreeDraft, WorktreePrepare?) -> SpatialWorktreeDraft) -> Unit = { _, _ -> },
    val onSearchSources: (sourceKey: String, query: String) -> Unit = { _, _ -> },
    val onSavePreset: (sourceKey: String, name: String, directories: String) -> Unit = { _, _, _ -> },
    val onSubmitCreate: (sourceKey: String) -> Unit = {},
    val onResetCreated: (sourceKey: String) -> Unit = {},
    val onOpenRename: (SpatialWorktreeTarget) -> Unit = {},
    val onCloseRename: () -> Unit = {},
    val onConfirmRename: (SpatialWorktreeTarget, String) -> Unit = { _, _ -> },
    val onOpenDelete: (SpatialWorktreeTarget) -> Unit = {},
    val onCloseDelete: () -> Unit = {},
    val onConfirmDelete: (SpatialWorktreeTarget, discardChanges: Boolean, deleteBranch: Boolean) -> Unit = { _, _, _ -> },
    val onReconcileDelete: (SpatialWorktreeTarget) -> Unit = {},
)

/**
 * Collapsible native Worktrees section mounted inside each computer card in [SpatialMachinesWorkbench].
 * Starts collapsed (progressive disclosure) and surfaces catalog inventory, agent launch,
 * capability-gated creation (Orca composer + basic fallback), rename, and preview-verified delete.
 */
@OptIn(ExperimentalLayoutApi::class)
@Composable
internal fun SpatialMachineWorktreesSection(
    machine: Machine,
    expanded: Boolean,
    onToggleExpanded: () -> Unit,
    state: SpatialUiState,
    callbacks: WorktreeManagerCallbacks,
    modifier: Modifier = Modifier,
) {
    val palette = LocalSpatialPalette.current
    val mid = machine.id
    val machineState = state.worktrees.machine(mid)
    val isDemo = state.workspaceMode == WorkspaceMode.Demo
    var showAllWorkspaces by rememberSaveable(mid) { mutableStateOf(false) }

    LaunchedEffect(mid, expanded, state.workspaceMode) {
        if (expanded && !machineState.loaded && !machineState.loading) {
            callbacks.onRefreshMachine(mid)
        }
    }

    val toggleLabel = if (machineState.loaded && machineState.workspaces.isNotEmpty()) {
        stringResource(R.string.spacepro_worktree_toggle_count, machineState.workspaces.size)
    } else {
        stringResource(R.string.spacepro_worktree_toggle)
    }

    Column(
        modifier = modifier.fillMaxWidth(),
        verticalArrangement = Arrangement.spacedBy(SpatialTokens.GapCozy),
    ) {
        Row(
            modifier = Modifier.fillMaxWidth(),
            verticalAlignment = Alignment.CenterVertically,
            horizontalArrangement = Arrangement.spacedBy(SpatialTokens.GapCozy),
        ) {
            val expandedStateLabel = stringResource(
                if (expanded) R.string.spacepro_state_expanded else R.string.spacepro_state_collapsed,
            )
            Button(
                onClick = onToggleExpanded,
                size = ButtonDefaults.Regular,
                modifier = Modifier
                    .spatialCompactHitTarget()
                    .semantics { stateDescription = expandedStateLabel },
                colors = ButtonDefaults.buttonColors(
                    containerColor = if (expanded) palette.accentFill else palette.controlFill,
                    contentColor = if (expanded) palette.onAccent else palette.primaryInk,
                ),
            ) {
                Text(text = toggleLabel, style = spatialMetaStyle(), maxLines = 1)
            }
            if (expanded) {
                SpatialGitPillButton(
                    label = stringResource(R.string.spacepro_workbench_refresh),
                    onClick = { callbacks.onRefreshMachine(mid) },
                    enabled = !machineState.loading,
                )
            }
            if (expanded && machineState.access == SpatialWorktreeAccess.ReadOnly) {
                WorkbenchTag(
                    label = stringResource(R.string.spacepro_worktree_read_only_tag),
                    accent = palette.workingText,
                )
            } else if (expanded && machineState.access == SpatialWorktreeAccess.Checking && machineState.loaded) {
                WorkbenchTag(
                    label = stringResource(R.string.spacepro_worktree_checking_access_tag),
                    accent = palette.secondaryInk,
                )
            }
        }

        if (!expanded) return

        machineState.feedback?.let { fb ->
            SpatialWorktreeFeedbackBanner(
                feedback = fb,
                onDismiss = { callbacks.onDismissFeedback(mid) },
            )
        }

        if (!machineState.error.isNullOrBlank()) {
            SpatialWorktreeFeedbackBanner(
                feedback = SpatialWorktreeFeedback(detail = machineState.error, isError = true),
                onDismiss = { callbacks.onDismissFeedback(mid) },
            )
        }

        if (machineState.loaded && !machineState.complete) {
            Text(
                text = stringResource(R.string.spacepro_worktree_partial_catalog),
                style = spatialMetaStyle(),
                color = palette.workingText,
            )
        }

        val orphanedDeletes = remember(mid, machineState.workspaces, state.worktrees.mutationByTargetKey) {
            SpatialWorktreeModel.orphanedDispatchedDeletes(
                machineId = mid,
                workspaces = machineState.workspaces,
                mutations = state.worktrees.mutationByTargetKey,
            )
        }

        if (machineState.loading && machineState.workspaces.isEmpty() && orphanedDeletes.isEmpty()) {
            Text(
                text = stringResource(R.string.spacepro_worktree_loading),
                style = spatialMetaStyle(),
                color = palette.secondaryInk,
            )
            return
        }

        if (machineState.workspaces.isEmpty() && orphanedDeletes.isEmpty()) {
            Text(
                text = stringResource(R.string.spacepro_worktree_empty),
                style = spatialMetaStyle(),
                color = palette.secondaryInk,
            )
            return
        }

        val ordered = remember(machineState.workspaces) {
            machineState.workspaces.sortedWith(
                compareBy<AgentWorkspace>(
                    { it.projectName.orEmpty().lowercase() },
                    { it.isMain != true },
                    { SpatialWorktreeModel.workspaceLabel(it).lowercase() },
                ),
            )
        }
        val visible = if (showAllWorkspaces) ordered else ordered.take(8)

        visible.forEach { ws ->
            val target = remember(ws) { SpatialWorktreeModel.targetOf(ws) }
            val gate = remember(target, machineState.workspaces, state.deduplicatedMachines, machineState.access, isDemo) {
                SpatialWorktreeModel.resolveGate(
                    target = target,
                    rows = machineState.workspaces,
                    machines = state.deduplicatedMachines,
                    access = machineState.access,
                    demoMode = isDemo,
                )
            }
            val createSession = state.worktrees.createBySourceKey[target.key]
            val mutationSession = state.worktrees.mutationByTargetKey[target.key]
            val isCreateOpen = state.worktrees.activeCreateSourceKey == target.key
            val isRenameOpen = state.worktrees.activeRenameTargetKey == target.key
            val isDeleteOpen = state.worktrees.activeDeleteTargetKey == target.key

            SpatialWorktreeRowCard(
                machine = machine,
                workspace = ws,
                target = target,
                gate = gate,
                startingQuickAgent = state.startingQuickAgent,
                createSession = createSession,
                mutationSession = mutationSession,
                isCreateOpen = isCreateOpen,
                isRenameOpen = isRenameOpen,
                isDeleteOpen = isDeleteOpen,
                callbacks = callbacks,
            )
        }

        if (ordered.size > 8) {
            SpatialGitPillButton(
                label = if (showAllWorkspaces) {
                    stringResource(R.string.spacepro_git_list_show_less)
                } else {
                    stringResource(R.string.spacepro_git_list_show_all, ordered.size)
                },
                onClick = { showAllWorkspaces = !showAllWorkspaces },
            )
        }

        // Keep reconcile/dismiss reachable when a dispatched deletion's row already vanished on refresh.
        orphanedDeletes.forEach { session ->
            val orphanGate = remember(session.target, machineState.workspaces, state.deduplicatedMachines, machineState.access, isDemo) {
                SpatialWorktreeModel.resolveGate(
                    target = session.target,
                    rows = machineState.workspaces,
                    machines = state.deduplicatedMachines,
                    access = machineState.access,
                    demoMode = isDemo,
                )
            }
            val isOrphanOpen = state.worktrees.activeDeleteTargetKey == session.target.key
            Column(
                modifier = Modifier
                    .fillMaxWidth()
                    .readingSurface(fill = palette.readingInset)
                    .border(1.dp, palette.dangerAccent.copy(alpha = 0.45f), RoundedCornerShape(SpatialTokens.CardRadius))
                    .padding(horizontal = 16.dp, vertical = 14.dp),
                verticalArrangement = Arrangement.spacedBy(SpatialTokens.GapCozy),
            ) {
                FlowRow(
                    modifier = Modifier.fillMaxWidth(),
                    horizontalArrangement = Arrangement.spacedBy(8.dp),
                    verticalArrangement = Arrangement.spacedBy(6.dp),
                ) {
                    Text(
                        text = session.target.label,
                        style = spatialBodyStyle().copy(fontWeight = FontWeight.SemiBold),
                        color = palette.primaryInk,
                        maxLines = 1,
                        overflow = TextOverflow.Ellipsis,
                    )
                    WorkbenchTag(
                        label = stringResource(R.string.spacepro_worktree_unconfirmed_delete),
                        accent = palette.dangerAccent,
                    )
                }
                if (session.target.cwd.isNotBlank()) {
                    Text(
                        text = session.target.cwd,
                        style = spatialMetaStyle().copy(fontFamily = FontFamily.Monospace),
                        color = palette.secondaryInk,
                        maxLines = 1,
                        overflow = TextOverflow.Ellipsis,
                    )
                }
                if (isOrphanOpen) {
                    SpatialWorktreeDeletePanel(
                        target = session.target,
                        session = session,
                        gate = orphanGate,
                        onConfirm = { discard, delBranch -> callbacks.onConfirmDelete(session.target, discard, delBranch) },
                        onReconcile = { callbacks.onReconcileDelete(session.target) },
                        onCancel = callbacks.onCloseDelete,
                    )
                } else {
                    SpatialGitPillButton(
                        label = stringResource(R.string.spacepro_worktree_check_status),
                        onClick = { callbacks.onOpenDelete(session.target) },
                        enabled = orphanGate.canReconcile && !session.busy,
                        tone = SpatialGitButtonTone.DangerSubtle,
                    )
                }
            }
        }
    }
}

@OptIn(ExperimentalLayoutApi::class)
@Composable
private fun SpatialWorktreeRowCard(
    machine: Machine,
    workspace: AgentWorkspace,
    target: SpatialWorktreeTarget,
    gate: SpatialWorktreeGate,
    startingQuickAgent: Boolean,
    createSession: SpatialWorktreeCreateSession?,
    mutationSession: SpatialWorktreeMutationSession?,
    isCreateOpen: Boolean,
    isRenameOpen: Boolean,
    isDeleteOpen: Boolean,
    callbacks: WorktreeManagerCallbacks,
) {
    val palette = LocalSpatialPalette.current
    val dispatchedDelete = mutationSession?.dispatched == true &&
        mutationSession.phase != SpatialWorktreeMutationPhase.Removed
    val isAvailable = machine.online && workspace.online != false && workspace.available != false

    Column(
        modifier = Modifier
            .fillMaxWidth()
            .readingSurface(fill = palette.readingInset)
            .border(1.dp, palette.subtleBorder, RoundedCornerShape(SpatialTokens.CardRadius))
            .padding(horizontal = 16.dp, vertical = 14.dp),
        verticalArrangement = Arrangement.spacedBy(SpatialTokens.GapCozy),
    ) {
        // Title + branch/role tags
        Column(verticalArrangement = Arrangement.spacedBy(4.dp)) {
            FlowRow(
                modifier = Modifier.fillMaxWidth(),
                horizontalArrangement = Arrangement.spacedBy(8.dp),
                verticalArrangement = Arrangement.spacedBy(6.dp),
            ) {
                Text(
                    text = target.label,
                    style = spatialBodyStyle().copy(fontWeight = FontWeight.SemiBold),
                    color = palette.primaryInk,
                    maxLines = 1,
                    overflow = TextOverflow.Ellipsis,
                )
                workspace.branch?.takeIf(String::isNotBlank)?.let { branch ->
                    WorkbenchTag(label = branch, accent = palette.accent)
                }
                if (workspace.isMain == true) {
                    WorkbenchTag(
                        label = stringResource(R.string.spacepro_worktree_tag_main),
                        accent = palette.strongAccentInk,
                    )
                } else if (workspace.workspaceKind == "folder") {
                    WorkbenchTag(
                        label = stringResource(R.string.spacepro_worktree_tag_folder),
                        accent = palette.secondaryInk,
                    )
                } else {
                    WorkbenchTag(
                        label = stringResource(R.string.spacepro_worktree_tag_linked),
                        accent = palette.unreadText,
                    )
                }
                if (!isAvailable) {
                    WorkbenchTag(
                        label = stringResource(R.string.spacepro_worktree_tag_unavailable),
                        accent = palette.workingText,
                    )
                }
            }
            if (workspace.cwd.isNotBlank()) {
                Text(
                    text = workspace.cwd,
                    style = spatialMetaStyle().copy(fontFamily = FontFamily.Monospace),
                    color = palette.secondaryInk,
                    maxLines = 1,
                    overflow = TextOverflow.Ellipsis,
                )
            }
        }

        // Actions row
        FlowRow(
            modifier = Modifier.fillMaxWidth(),
            horizontalArrangement = Arrangement.spacedBy(SpatialTokens.GapCozy),
            verticalArrangement = Arrangement.spacedBy(SpatialTokens.GapCozy),
        ) {
            SpatialGitPillButton(
                label = stringResource(R.string.spacepro_worktree_launch_agent),
                onClick = { callbacks.onLaunchAgentInWorktree(machine.id, workspace) },
                enabled = isAvailable && !startingQuickAgent && !dispatchedDelete,
            )
            if (target.kind == SpatialWorktreeModel.ORCA_KIND && gate.canCreate) {
                SpatialGitPillButton(
                    label = stringResource(R.string.spacepro_worktree_new_cta),
                    onClick = {
                        if (isCreateOpen) callbacks.onCloseCreate() else callbacks.onOpenCreate(target)
                    },
                    tone = if (isCreateOpen) SpatialGitButtonTone.Primary else SpatialGitButtonTone.Neutral,
                )
            }
            if (target.kind == SpatialWorktreeModel.ORCA_KIND && !dispatchedDelete && gate.canRename) {
                SpatialGitPillButton(
                    label = stringResource(R.string.spacepro_worktree_rename_cta),
                    onClick = {
                        if (isRenameOpen) callbacks.onCloseRename() else callbacks.onOpenRename(target)
                    },
                    tone = if (isRenameOpen) SpatialGitButtonTone.Primary else SpatialGitButtonTone.Neutral,
                )
            }
            if (dispatchedDelete) {
                SpatialGitPillButton(
                    label = stringResource(R.string.spacepro_worktree_check_status),
                    onClick = { callbacks.onOpenDelete(target) },
                    enabled = gate.canReconcile,
                    tone = SpatialGitButtonTone.DangerSubtle,
                )
            } else if (target.kind == SpatialWorktreeModel.ORCA_KIND && gate.canDelete) {
                SpatialGitPillButton(
                    label = stringResource(R.string.spacepro_worktree_delete_cta),
                    onClick = {
                        if (isDeleteOpen) callbacks.onCloseDelete() else callbacks.onOpenDelete(target)
                    },
                    tone = if (isDeleteOpen) SpatialGitButtonTone.DangerSolid else SpatialGitButtonTone.DangerSubtle,
                )
            }
        }

        if (gate.deleteProtection != null && target.kind == SpatialWorktreeModel.ORCA_KIND && gate.blockReason == null) {
            Text(
                text = when (gate.deleteProtection) {
                    SpatialWorktreeBlockReason.ProtectedMain -> stringResource(R.string.spacepro_worktree_protected_main)
                    SpatialWorktreeBlockReason.HasChildren -> stringResource(R.string.spacepro_worktree_protected_children)
                    else -> ""
                },
                style = spatialMetaStyle(),
                color = palette.tertiaryInk,
            )
        }

        if (isRenameOpen) {
            SpatialWorktreeRenamePanel(
                target = target,
                session = mutationSession,
                gate = gate,
                onConfirm = { newName -> callbacks.onConfirmRename(target, newName) },
                onCancel = callbacks.onCloseRename,
            )
        }

        if (isDeleteOpen && mutationSession != null) {
            SpatialWorktreeDeletePanel(
                target = target,
                session = mutationSession,
                gate = gate,
                onConfirm = { discard, delBranch -> callbacks.onConfirmDelete(target, discard, delBranch) },
                onReconcile = { callbacks.onReconcileDelete(target) },
                onCancel = callbacks.onCloseDelete,
            )
        }

        if (isCreateOpen && createSession != null) {
            SpatialWorktreeCreatePanel(
                session = createSession,
                gate = gate,
                callbacks = callbacks,
            )
        }
    }
}

@Composable
private fun SpatialWorktreeRenamePanel(
    target: SpatialWorktreeTarget,
    session: SpatialWorktreeMutationSession?,
    gate: SpatialWorktreeGate,
    onConfirm: (String) -> Unit,
    onCancel: () -> Unit,
) {
    val palette = LocalSpatialPalette.current
    var draftName by rememberSaveable(target.key) { mutableStateOf(target.label) }
    val busy = session?.phase == SpatialWorktreeMutationPhase.Renaming
    val placeholder = stringResource(R.string.spacepro_worktree_rename_placeholder)
    val gateBlockMsg = if (!gate.canRename) localizedGateBlockReason(gate, forDelete = false) else null

    Column(
        modifier = Modifier
            .fillMaxWidth()
            .clip(RoundedCornerShape(SpatialTokens.ControlRadius))
            .background(palette.cardSurface)
            .border(1.dp, palette.subtleBorder, RoundedCornerShape(SpatialTokens.ControlRadius))
            .padding(14.dp),
        verticalArrangement = Arrangement.spacedBy(SpatialTokens.GapCozy),
    ) {
        Text(
            text = stringResource(R.string.spacepro_worktree_rename_title),
            style = spatialMetaStyle().copy(fontWeight = FontWeight.SemiBold),
            color = palette.primaryInk,
        )
        SpatialWorktreeTextInput(
            value = draftName,
            onValueChange = { draftName = it },
            placeholder = placeholder,
            enabled = !busy && gate.canRename,
        )
        (gateBlockMsg ?: localizedMutationError(session))?.let { errMsg ->
            Text(text = errMsg, style = spatialMetaStyle(), color = palette.dangerAccent)
        }
        Row(horizontalArrangement = Arrangement.spacedBy(SpatialTokens.GapCozy)) {
            SpatialGitPillButton(
                label = stringResource(R.string.spacepro_cancel),
                onClick = onCancel,
                enabled = !busy,
            )
            SpatialGitPillButton(
                label = stringResource(R.string.spacepro_worktree_rename_save),
                onClick = { onConfirm(draftName) },
                enabled = !busy && gate.canRename && draftName.trim().isNotEmpty() && draftName.trim() != target.label,
                tone = SpatialGitButtonTone.Primary,
            )
        }
    }
}

@Composable
private fun SpatialWorktreeDeletePanel(
    target: SpatialWorktreeTarget,
    session: SpatialWorktreeMutationSession,
    gate: SpatialWorktreeGate,
    onConfirm: (discardChanges: Boolean, deleteBranch: Boolean) -> Unit,
    onReconcile: () -> Unit,
    onCancel: () -> Unit,
) {
    val palette = LocalSpatialPalette.current
    val preview = session.preview
    val busy = session.busy
    var discardChanges by rememberSaveable(target.key, preview?.previewToken.orEmpty()) { mutableStateOf(false) }
    var deleteBranch by rememberSaveable(target.key, preview?.previewToken.orEmpty()) { mutableStateOf(false) }
    val deleteGateBlockMsg = if (!gate.canDelete) localizedGateBlockReason(gate, forDelete = true) else null
    val reconcileGateBlockMsg = if (!gate.canReconcile) localizedGateBlockReason(gate, forDelete = false) else null

    Column(
        modifier = Modifier
            .fillMaxWidth()
            .clip(RoundedCornerShape(SpatialTokens.ControlRadius))
            .background(palette.dangerContainer)
            .border(1.dp, palette.dangerAccent.copy(alpha = 0.45f), RoundedCornerShape(SpatialTokens.ControlRadius))
            .padding(14.dp),
        verticalArrangement = Arrangement.spacedBy(SpatialTokens.GapCozy),
    ) {
        Text(
            text = stringResource(R.string.spacepro_worktree_delete_title, target.label),
            style = spatialMetaStyle().copy(fontWeight = FontWeight.SemiBold),
            color = palette.dangerAccent,
        )
        when (session.phase) {
            SpatialWorktreeMutationPhase.Previewing -> {
                Text(
                    text = stringResource(R.string.spacepro_worktree_delete_previewing),
                    style = spatialMetaStyle(),
                    color = palette.secondaryInk,
                )
            }
            SpatialWorktreeMutationPhase.Deleting, SpatialWorktreeMutationPhase.Checking -> {
                Text(
                    text = stringResource(
                        if (session.phase == SpatialWorktreeMutationPhase.Deleting) {
                            R.string.spacepro_worktree_deleting
                        } else {
                            R.string.spacepro_worktree_checking_status
                        },
                    ),
                    style = spatialMetaStyle(),
                    color = palette.secondaryInk,
                )
            }
            SpatialWorktreeMutationPhase.Ready -> {
                if (preview != null) {
                    val isFolder = preview.folder == true
                    val dirty = preview.dirty ?: 0
                    Text(
                        text = preview.path,
                        style = spatialMetaStyle().copy(fontFamily = FontFamily.Monospace),
                        color = palette.primaryInk,
                        maxLines = 2,
                        overflow = TextOverflow.Ellipsis,
                    )
                    if (!isFolder && dirty > 0) {
                        Text(
                            text = pluralStringResource(R.plurals.spacepro_worktree_dirty_count, dirty, dirty),
                            style = spatialMetaStyle().copy(fontWeight = FontWeight.SemiBold),
                            color = palette.dangerAccent,
                        )
                        SpatialWorktreeSwitchPill(
                            label = stringResource(R.string.spacepro_worktree_delete_discard_toggle),
                            checked = discardChanges,
                            onCheckedChange = { discardChanges = it },
                            enabled = !busy && gate.canDelete,
                            danger = true,
                        )
                    }
                    if (!isFolder && !preview.branch.isNullOrBlank()) {
                        SpatialWorktreeSwitchPill(
                            label = stringResource(R.string.spacepro_worktree_delete_branch_toggle, preview.branch.orEmpty()),
                            checked = deleteBranch,
                            onCheckedChange = { deleteBranch = it },
                            enabled = !busy && gate.canDelete,
                        )
                    }
                    (deleteGateBlockMsg ?: localizedMutationError(session))?.let { errMsg ->
                        Text(text = errMsg, style = spatialMetaStyle(), color = palette.dangerAccent)
                    }
                    val canConfirmDelete = !busy && gate.canDelete && (isFolder || dirty == 0 || discardChanges)
                    Row(
                        modifier = Modifier.fillMaxWidth(),
                        verticalAlignment = Alignment.CenterVertically,
                        horizontalArrangement = Arrangement.spacedBy(SpatialTokens.DestructiveGap),
                    ) {
                        SpatialGitPillButton(
                            label = stringResource(R.string.spacepro_cancel),
                            onClick = onCancel,
                            enabled = !busy,
                        )
                        SpatialGitPillButton(
                            label = stringResource(R.string.spacepro_worktree_delete_confirm_cta),
                            onClick = { onConfirm(discardChanges, deleteBranch) },
                            enabled = canConfirmDelete,
                            tone = SpatialGitButtonTone.DangerSolid,
                        )
                    }
                }
            }
            SpatialWorktreeMutationPhase.Uncertain -> {
                (reconcileGateBlockMsg ?: localizedMutationError(session))?.let { errMsg ->
                    Text(text = errMsg, style = spatialMetaStyle(), color = palette.dangerAccent)
                }
                Row(horizontalArrangement = Arrangement.spacedBy(SpatialTokens.DestructiveGap)) {
                    SpatialGitPillButton(
                        label = stringResource(R.string.spacepro_close),
                        onClick = onCancel,
                    )
                    SpatialGitPillButton(
                        label = stringResource(R.string.spacepro_worktree_check_status),
                        onClick = onReconcile,
                        enabled = gate.canReconcile && !busy,
                        tone = SpatialGitButtonTone.Primary,
                    )
                }
            }
            else -> {
                (deleteGateBlockMsg ?: localizedMutationError(session))?.let { errMsg ->
                    Text(text = errMsg, style = spatialMetaStyle(), color = palette.dangerAccent)
                }
                SpatialGitPillButton(
                    label = stringResource(R.string.spacepro_close),
                    onClick = onCancel,
                )
            }
        }
    }
}

@OptIn(ExperimentalLayoutApi::class)
@Composable
private fun SpatialWorktreeCreatePanel(
    session: SpatialWorktreeCreateSession,
    gate: SpatialWorktreeGate,
    callbacks: WorktreeManagerCallbacks,
) {
    val palette = LocalSpatialPalette.current
    val sourceKey = session.target.key
    val prepare = session.prepare
    val composer = prepare?.composer?.takeIf { !session.draft.basicMode }
    val locked = session.locked
    var searchOpen by rememberSaveable(sourceKey) { mutableStateOf(false) }
    var presetFormOpen by rememberSaveable(sourceKey) { mutableStateOf(false) }
    var presetName by rememberSaveable(sourceKey) { mutableStateOf("") }
    var presetDirs by rememberSaveable(sourceKey) { mutableStateOf("") }
    var lastObservedPresetSaveEpoch by rememberSaveable(sourceKey) { mutableStateOf(session.presetSaveEpoch) }
    LaunchedEffect(session.presetSaveEpoch) {
        if (session.presetSaveEpoch > lastObservedPresetSaveEpoch) {
            lastObservedPresetSaveEpoch = session.presetSaveEpoch
            presetName = ""
            presetDirs = ""
            presetFormOpen = false
        }
    }

    Column(
        modifier = Modifier
            .fillMaxWidth()
            .clip(RoundedCornerShape(SpatialTokens.ControlRadius))
            .background(palette.cardSurface)
            .border(1.dp, palette.subtleBorder, RoundedCornerShape(SpatialTokens.ControlRadius))
            .padding(14.dp),
        verticalArrangement = Arrangement.spacedBy(SpatialTokens.GapCozy),
    ) {
        Row(
            modifier = Modifier.fillMaxWidth(),
            verticalAlignment = Alignment.CenterVertically,
            horizontalArrangement = Arrangement.spacedBy(SpatialTokens.GapCozy),
        ) {
            Text(
                text = stringResource(R.string.spacepro_worktree_create_title, session.target.label),
                style = spatialMetaStyle().copy(fontWeight = FontWeight.SemiBold),
                color = palette.primaryInk,
                modifier = Modifier.weight(1f),
            )
            SpatialGitPillButton(
                label = stringResource(R.string.spacepro_close),
                onClick = callbacks.onCloseCreate,
            )
        }

        if (session.phase == SpatialWorktreeCreatePhase.Preparing) {
            Text(
                text = stringResource(R.string.spacepro_worktree_preparing),
                style = spatialMetaStyle(),
                color = palette.secondaryInk,
            )
            return
        }

        if (session.phase == SpatialWorktreeCreatePhase.PrepareFailed) {
            Text(
                text = if (session.prepareOutdated) {
                    stringResource(R.string.spacepro_worktree_err_outdated)
                } else {
                    session.prepareError ?: stringResource(R.string.spacepro_worktree_prepare_failed)
                },
                style = spatialMetaStyle(),
                color = palette.dangerAccent,
            )
            Row(horizontalArrangement = Arrangement.spacedBy(SpatialTokens.GapCozy)) {
                SpatialGitPillButton(
                    label = stringResource(R.string.spacepro_retry),
                    onClick = { callbacks.onRetryPrepare(sourceKey) },
                )
                if (session.basicFallbackAvailable) {
                    SpatialGitPillButton(
                        label = stringResource(R.string.spacepro_worktree_use_basic),
                        onClick = { callbacks.onUseBasicCreate(sourceKey) },
                        tone = SpatialGitButtonTone.Primary,
                    )
                }
            }
            return
        }

        if (session.phase == SpatialWorktreeCreatePhase.Created && session.created != null) {
            Text(
                text = stringResource(
                    R.string.spacepro_worktree_created_summary,
                    session.created.branch.ifBlank { session.created.path },
                ),
                style = spatialMetaStyle().copy(fontWeight = FontWeight.SemiBold),
                color = palette.positiveText,
            )
            Text(
                text = session.created.path,
                style = spatialMetaStyle().copy(fontFamily = FontFamily.Monospace),
                color = palette.secondaryInk,
                maxLines = 2,
                overflow = TextOverflow.Ellipsis,
            )
            SpatialGitPillButton(
                label = stringResource(R.string.spacepro_worktree_create_another),
                onClick = { callbacks.onResetCreated(sourceKey) },
            )
            return
        }

        if (composer != null) {
            // Base ref selector chips — keep active draft ref visible even when refs exceed 6.
            val effectiveBaseRef = session.draft.baseRef.ifEmpty { composer.baseRef }
            val refChoices = remember(effectiveBaseRef, composer.baseRef, composer.refs) {
                (listOf(effectiveBaseRef, composer.baseRef) + composer.refs)
                    .filter(String::isNotBlank)
                    .distinct()
                    .take(6)
            }
            if (refChoices.isNotEmpty()) {
                Text(
                    text = stringResource(R.string.spacepro_worktree_base_ref_label),
                    style = spatialMetaStyle(),
                    color = palette.secondaryInk,
                )
                FlowRow(
                    horizontalArrangement = Arrangement.spacedBy(8.dp),
                    verticalArrangement = Arrangement.spacedBy(8.dp),
                ) {
                    refChoices.forEach { ref ->
                        val selected = effectiveBaseRef == ref
                        SpatialGitPillButton(
                            label = ref,
                            onClick = {
                                callbacks.onUpdateCreateDraft(sourceKey) { d, _ -> d.copy(baseRef = ref) }
                            },
                            enabled = !locked,
                            tone = if (selected) SpatialGitButtonTone.Primary else SpatialGitButtonTone.Neutral,
                            selected = selected,
                        )
                    }
                }
            }

            // Optional name + branch override
            SpatialWorktreeTextInput(
                value = session.draft.name,
                onValueChange = { v -> callbacks.onUpdateCreateDraft(sourceKey) { d, _ -> d.copy(name = v) } },
                placeholder = stringResource(R.string.spacepro_worktree_name_placeholder),
                enabled = !locked,
            )
            if (composer.has("branch_override")) {
                SpatialWorktreeTextInput(
                    value = session.draft.branch,
                    onValueChange = { v -> callbacks.onUpdateCreateDraft(sourceKey) { d, _ -> d.copy(branch = v) } },
                    placeholder = stringResource(R.string.spacepro_worktree_branch_override_placeholder),
                    enabled = !locked,
                    monospace = true,
                )
            }

            // Optional GitHub issue / PR source search
            if (composer.has("source.github")) {
                Row(
                    verticalAlignment = Alignment.CenterVertically,
                    horizontalArrangement = Arrangement.spacedBy(SpatialTokens.GapCozy),
                ) {
                    SpatialWorktreeSwitchPill(
                        label = stringResource(R.string.spacepro_worktree_github_source_toggle),
                        checked = searchOpen || session.draft.source != null,
                        onCheckedChange = {
                            searchOpen = !searchOpen
                            if (searchOpen && session.sources.isEmpty()) {
                                callbacks.onSearchSources(sourceKey, session.searchQuery)
                            }
                        },
                        enabled = !locked,
                    )
                    session.draft.source?.let { picked ->
                        WorkbenchTag(label = "#${picked.number}", accent = palette.accent)
                        SpatialGitPillButton(
                            label = stringResource(R.string.spacepro_files_browse_search_clear),
                            onClick = {
                                callbacks.onUpdateCreateDraft(sourceKey) { d, _ -> d.copy(source = null) }
                            },
                            enabled = !locked,
                        )
                    }
                }
                if (searchOpen && !locked) {
                    Row(
                        modifier = Modifier.fillMaxWidth(),
                        verticalAlignment = Alignment.CenterVertically,
                        horizontalArrangement = Arrangement.spacedBy(SpatialTokens.GapCozy),
                    ) {
                        var queryDraft by rememberSaveable(sourceKey) { mutableStateOf(session.searchQuery) }
                        SpatialWorktreeTextInput(
                            value = queryDraft,
                            onValueChange = { queryDraft = it },
                            placeholder = stringResource(R.string.spacepro_worktree_github_search_placeholder),
                            enabled = !locked,
                            modifier = Modifier.weight(1f),
                        )
                        SpatialGitPillButton(
                            label = stringResource(R.string.spacepro_worktree_github_search_cta),
                            onClick = { callbacks.onSearchSources(sourceKey, queryDraft) },
                            enabled = !session.searchingSources,
                        )
                    }
                    if (!session.sourcesMessage.isNullOrBlank()) {
                        Text(text = session.sourcesMessage, style = spatialMetaStyle(), color = palette.workingText)
                    }
                    session.sources.take(5).forEach { src ->
                        val selected = session.draft.source?.sourceId == src.sourceId
                        Row(
                            modifier = Modifier
                                .fillMaxWidth()
                                .clip(RoundedCornerShape(SpatialTokens.ControlRadius))
                                .background(palette.readingInset)
                                .border(1.dp, palette.subtleBorder, RoundedCornerShape(SpatialTokens.ControlRadius))
                                .padding(horizontal = 12.dp, vertical = 8.dp),
                            verticalAlignment = Alignment.CenterVertically,
                            horizontalArrangement = Arrangement.spacedBy(10.dp),
                        ) {
                            Text(
                                text = "#${src.number} ${src.title}",
                                style = spatialMetaStyle(),
                                color = palette.primaryInk,
                                maxLines = 1,
                                overflow = TextOverflow.Ellipsis,
                                modifier = Modifier.weight(1f),
                            )
                            SpatialGitPillButton(
                                label = stringResource(
                                    if (selected) R.string.spacepro_worktree_source_selected else R.string.spacepro_worktree_source_pick,
                                ),
                                onClick = {
                                    callbacks.onUpdateCreateDraft(sourceKey) { d, _ ->
                                        d.copy(source = if (selected) null else src)
                                    }
                                },
                                tone = if (selected) SpatialGitButtonTone.Primary else SpatialGitButtonTone.Neutral,
                                selected = selected,
                            )
                        }
                    }
                }
            }

            // Optional sparse checkout presets
            if (composer.has("sparse_presets")) {
                FlowRow(
                    horizontalArrangement = Arrangement.spacedBy(8.dp),
                    verticalArrangement = Arrangement.spacedBy(8.dp),
                ) {
                    val fullCheckoutSelected = session.draft.presetId.isEmpty()
                    SpatialGitPillButton(
                        label = stringResource(R.string.spacepro_worktree_preset_full),
                        onClick = {
                            callbacks.onUpdateCreateDraft(sourceKey) { d, _ -> d.copy(presetId = "") }
                        },
                        enabled = !locked,
                        tone = if (fullCheckoutSelected) SpatialGitButtonTone.Primary else SpatialGitButtonTone.Neutral,
                        selected = fullCheckoutSelected,
                    )
                    composer.presets.take(6).forEach { preset ->
                        val selected = session.draft.presetId == preset.id
                        SpatialGitPillButton(
                            label = SpatialWorktreeModel.presetLabel(preset),
                            onClick = {
                                callbacks.onUpdateCreateDraft(sourceKey) { d, _ -> d.copy(presetId = preset.id) }
                            },
                            enabled = !locked,
                            tone = if (selected) SpatialGitButtonTone.Primary else SpatialGitButtonTone.Neutral,
                            selected = selected,
                        )
                    }
                    SpatialGitPillButton(
                        label = stringResource(R.string.spacepro_worktree_preset_new),
                        onClick = { presetFormOpen = !presetFormOpen },
                        enabled = !locked && !session.savingPreset,
                        selected = presetFormOpen,
                    )
                }
                if (presetFormOpen && !locked) {
                    SpatialWorktreeTextInput(
                        value = presetName,
                        onValueChange = { presetName = it },
                        placeholder = stringResource(R.string.spacepro_worktree_preset_name_placeholder),
                        enabled = !session.savingPreset,
                    )
                    SpatialWorktreeTextInput(
                        value = presetDirs,
                        onValueChange = { presetDirs = it },
                        placeholder = stringResource(R.string.spacepro_worktree_preset_dirs_placeholder),
                        enabled = !session.savingPreset,
                        monospace = true,
                        multiline = true,
                    )
                    SpatialGitPillButton(
                        label = stringResource(R.string.spacepro_worktree_preset_save),
                        onClick = {
                            callbacks.onSavePreset(sourceKey, presetName, presetDirs)
                        },
                        enabled = !session.savingPreset && presetName.trim().isNotEmpty() && presetDirs.trim().isNotEmpty(),
                        tone = SpatialGitButtonTone.Primary,
                    )
                }
            }
        } else {
            // Basic branch + path form (fallback when Orca composer is unavailable)
            if (prepare?.automaticName == true) {
                SpatialWorktreeSwitchPill(
                    label = stringResource(R.string.spacepro_worktree_auto_name_toggle),
                    checked = session.draft.automaticName,
                    onCheckedChange = { checked ->
                        callbacks.onUpdateCreateDraft(sourceKey) { d, _ ->
                            d.copy(automaticName = checked)
                        }
                    },
                    enabled = !locked,
                )
            }
            if (!session.draft.automaticName) {
                SpatialWorktreeTextInput(
                    value = session.draft.branch,
                    onValueChange = { v ->
                        callbacks.onUpdateCreateDraft(sourceKey) { d, prep ->
                            val base = prep?.path.orEmpty()
                            d.copy(
                                branch = v,
                                path = if (d.pathEdited) d.path else SpatialWorktreeModel.suggestedPath(base, v),
                            )
                        }
                    },
                    placeholder = stringResource(R.string.spacepro_worktree_branch_placeholder),
                    enabled = !locked,
                    monospace = true,
                )
                SpatialWorktreeTextInput(
                    value = session.draft.path,
                    onValueChange = { v ->
                        callbacks.onUpdateCreateDraft(sourceKey) { d, prep ->
                            if (v.isEmpty()) {
                                d.copy(
                                    path = SpatialWorktreeModel.suggestedPath(prep?.path.orEmpty(), d.branch),
                                    pathEdited = false,
                                )
                            } else {
                                d.copy(path = v, pathEdited = true)
                            }
                        }
                    },
                    placeholder = stringResource(R.string.spacepro_worktree_path_placeholder),
                    enabled = !locked,
                    monospace = true,
                )
            }
        }

        val createGateBlockMsg = if (!gate.canCreate) localizedGateBlockReason(gate, forDelete = false) else null
        // Validation / gate / transport errors
        (createGateBlockMsg ?: localizedCreateError(session))?.let { errMsg ->
            Text(text = errMsg, style = spatialMetaStyle(), color = palette.dangerAccent)
        }

        if (session.phase == SpatialWorktreeCreatePhase.Pending || session.phase == SpatialWorktreeCreatePhase.Unknown) {
            Text(
                text = stringResource(
                    if (session.phase == SpatialWorktreeCreatePhase.Pending) {
                        R.string.spacepro_worktree_create_pending
                    } else {
                        R.string.spacepro_worktree_create_unknown
                    },
                ),
                style = spatialMetaStyle(),
                color = palette.workingText,
            )
        }

        val submitLabel = when (session.phase) {
            SpatialWorktreeCreatePhase.Sending -> stringResource(R.string.spacepro_worktree_creating)
            SpatialWorktreeCreatePhase.Pending, SpatialWorktreeCreatePhase.Unknown ->
                stringResource(R.string.spacepro_worktree_check_status)
            else -> stringResource(R.string.spacepro_worktree_create_submit)
        }
        SpatialGitPillButton(
            label = submitLabel,
            onClick = { callbacks.onSubmitCreate(sourceKey) },
            enabled = !session.sending && gate.canCreate,
            tone = SpatialGitButtonTone.Primary,
        )
    }
}

@Composable
private fun SpatialWorktreeFeedbackBanner(
    feedback: SpatialWorktreeFeedback,
    onDismiss: () -> Unit,
) {
    val palette = LocalSpatialPalette.current
    val title = when (feedback.noticeKind) {
        SpatialWorktreeNoticeKind.Created -> stringResource(R.string.spacepro_worktree_notice_created)
        SpatialWorktreeNoticeKind.Renamed -> stringResource(R.string.spacepro_worktree_notice_renamed)
        SpatialWorktreeNoticeKind.Removed -> stringResource(R.string.spacepro_worktree_notice_removed)
        SpatialWorktreeNoticeKind.PresetSaved -> stringResource(R.string.spacepro_worktree_notice_preset_saved)
        null -> stringResource(R.string.spacepro_worktree_err_failed)
    }
    val containerFill = if (feedback.isError) palette.dangerContainer else palette.readingInset
    val textColor = if (feedback.isError) palette.dangerAccent else palette.positiveText
    Row(
        modifier = Modifier
            .fillMaxWidth()
            .readingSurface(fill = containerFill)
            .border(
                1.dp,
                if (feedback.isError) palette.dangerAccent.copy(alpha = 0.45f) else palette.subtleBorder,
                RoundedCornerShape(SpatialTokens.CardRadius),
            )
            .padding(horizontal = 16.dp, vertical = 12.dp),
        verticalAlignment = Alignment.CenterVertically,
        horizontalArrangement = Arrangement.spacedBy(SpatialTokens.GapCozy),
    ) {
        Column(modifier = Modifier.weight(1f), verticalArrangement = Arrangement.spacedBy(2.dp)) {
            Text(
                text = title,
                style = spatialMetaStyle().copy(fontWeight = FontWeight.SemiBold),
                color = textColor,
            )
            if (!feedback.detail.isNullOrBlank()) {
                Text(
                    text = feedback.detail,
                    style = spatialMetaStyle().copy(fontFamily = FontFamily.Monospace),
                    color = palette.secondaryInk,
                    maxLines = 2,
                    overflow = TextOverflow.Ellipsis,
                )
            }
        }
        SpatialGitPillButton(
            label = stringResource(R.string.spacepro_close),
            onClick = onDismiss,
        )
    }
}

@Composable
private fun SpatialWorktreeTextInput(
    value: String,
    onValueChange: (String) -> Unit,
    placeholder: String,
    enabled: Boolean,
    monospace: Boolean = false,
    multiline: Boolean = false,
    modifier: Modifier = Modifier,
) {
    val palette = LocalSpatialPalette.current
    Box(
        modifier = modifier
            .fillMaxWidth()
            .defaultMinSize(minHeight = SpatialTokens.CompactHitMin)
            .clip(RoundedCornerShape(SpatialTokens.ControlRadius))
            .background(palette.readingInset)
            .border(1.dp, palette.subtleBorder, RoundedCornerShape(SpatialTokens.ControlRadius))
            .padding(horizontal = 14.dp, vertical = 12.dp),
        contentAlignment = if (multiline) Alignment.TopStart else Alignment.CenterStart,
    ) {
        if (value.isEmpty()) {
            Text(
                text = placeholder,
                style = spatialBodyStyle(),
                color = palette.secondaryInk,
                maxLines = if (multiline) 2 else 1,
                overflow = TextOverflow.Ellipsis,
            )
        }
        BasicTextField(
            value = value,
            onValueChange = onValueChange,
            enabled = enabled,
            singleLine = !multiline,
            minLines = if (multiline) 3 else 1,
            maxLines = if (multiline) 5 else 1,
            textStyle = spatialBodyStyle().copy(
                fontFamily = if (monospace) FontFamily.Monospace else FontFamily.Default,
                color = if (enabled) palette.primaryInk else palette.secondaryInk,
            ),
            cursorBrush = SolidColor(palette.accent),
            keyboardOptions = KeyboardOptions(imeAction = if (multiline) ImeAction.Default else ImeAction.Done),
            modifier = Modifier
                .fillMaxWidth()
                .semantics { contentDescription = placeholder },
        )
    }
}

@Composable
private fun localizedCreateError(session: SpatialWorktreeCreateSession): String? {
    val kind = session.errorKind
    if (kind != null) return localizedWorktreeErrorKind(kind)
    return session.error?.takeIf(String::isNotBlank)
}

@Composable
private fun localizedMutationError(session: SpatialWorktreeMutationSession?): String? {
    if (session == null) return null
    val base = session.errorKind?.let { localizedWorktreeErrorKind(it) }
    val detail = session.error?.takeIf(String::isNotBlank)
    return listOfNotNull(base, detail).joinToString(" · ").ifEmpty { null }
}

@Composable
internal fun SpatialWorktreeSwitchPill(
    label: String,
    checked: Boolean,
    onCheckedChange: (Boolean) -> Unit,
    enabled: Boolean = true,
    danger: Boolean = false,
) {
    val palette = LocalSpatialPalette.current
    val shape = RoundedCornerShape(SpatialTokens.PillRadius)
    val stateLabel = stringResource(if (checked) R.string.spacepro_state_on else R.string.spacepro_state_off)
    val containerColor = when {
        !enabled -> palette.controlFill.copy(alpha = if (palette.isDark) 0.45f else 0.55f)
        checked && danger -> palette.dangerAccent
        checked -> palette.accentFill
        else -> palette.controlFill
    }
    val contentColor = when {
        !enabled -> palette.secondaryInk
        checked && danger -> palette.onDangerAccent
        checked -> palette.onAccent
        else -> palette.primaryInk
    }
    val borderColor = when {
        !enabled -> palette.subtleBorder
        checked && danger -> palette.dangerAccent
        checked && palette.isDark -> palette.strongAccentInk
        checked -> palette.accentFill
        else -> palette.subtleBorder
    }
    Box(
        modifier = Modifier
            .spatialCompactHitTarget()
            .clip(shape)
            .background(containerColor)
            .border(1.dp, borderColor, shape)
            .then(if (palette.isDark || !enabled) Modifier else Modifier.spatialHoverEffect())
            .toggleable(
                value = checked,
                enabled = enabled,
                role = Role.Switch,
                onValueChange = onCheckedChange,
            )
            .semantics(mergeDescendants = true) {
                stateDescription = stateLabel
                if (!enabled) disabled()
            }
            .padding(horizontal = 16.dp, vertical = 10.dp),
        contentAlignment = Alignment.Center,
    ) {
        Text(
            text = label,
            style = spatialMetaStyle().copy(fontWeight = if (checked) FontWeight.SemiBold else FontWeight.Medium),
            color = contentColor,
            maxLines = 1,
            overflow = TextOverflow.Ellipsis,
        )
    }
}

@Composable
private fun localizedGateBlockReason(gate: SpatialWorktreeGate, forDelete: Boolean): String? {
    val reason = gate.blockReason ?: if (forDelete) gate.deleteProtection else null
    return when (reason) {
        SpatialWorktreeBlockReason.ProtectedMain -> stringResource(R.string.spacepro_worktree_protected_main)
        SpatialWorktreeBlockReason.HasChildren -> stringResource(R.string.spacepro_worktree_protected_children)
        SpatialWorktreeBlockReason.ReadOnly -> stringResource(R.string.spacepro_worktree_read_only_tag)
        SpatialWorktreeBlockReason.CheckingAccess -> stringResource(R.string.spacepro_worktree_checking_access_tag)
        null -> null
        else -> stringResource(R.string.spacepro_worktree_err_unavailable)
    }
}

@Composable
private fun localizedWorktreeErrorKind(kind: SpatialWorktreeErrorKind): String = when (kind) {
    SpatialWorktreeErrorKind.BranchRequired -> stringResource(R.string.spacepro_worktree_err_branch_required)
    SpatialWorktreeErrorKind.BranchLeadingDash -> stringResource(R.string.spacepro_worktree_err_branch_dash)
    SpatialWorktreeErrorKind.BranchInvalidChars -> stringResource(R.string.spacepro_worktree_err_branch_chars)
    SpatialWorktreeErrorKind.BranchInvalidPattern -> stringResource(R.string.spacepro_worktree_err_branch_pattern)
    SpatialWorktreeErrorKind.BranchInvalidEdges -> stringResource(R.string.spacepro_worktree_err_branch_edges)
    SpatialWorktreeErrorKind.BranchInvalidPart -> stringResource(R.string.spacepro_worktree_err_branch_part)
    SpatialWorktreeErrorKind.PathRequired -> stringResource(R.string.spacepro_worktree_err_path_required)
    SpatialWorktreeErrorKind.BaseRefMissing -> stringResource(R.string.spacepro_worktree_err_base_missing)
    SpatialWorktreeErrorKind.Unsupported -> stringResource(R.string.spacepro_worktree_err_unsupported)
    SpatialWorktreeErrorKind.PreviewMismatch -> stringResource(R.string.spacepro_worktree_err_preview_mismatch)
    SpatialWorktreeErrorKind.RenameUncertain -> stringResource(R.string.spacepro_worktree_err_rename_uncertain)
    SpatialWorktreeErrorKind.DeleteUncertain -> stringResource(R.string.spacepro_worktree_err_delete_uncertain)
    SpatialWorktreeErrorKind.Unavailable -> stringResource(R.string.spacepro_worktree_err_unavailable)
}
