package persona.spacepro.ui

import androidx.compose.foundation.background
import androidx.compose.foundation.border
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
import androidx.compose.ui.graphics.Color
import androidx.compose.ui.graphics.SolidColor
import androidx.compose.ui.res.pluralStringResource
import androidx.compose.ui.res.stringResource
import androidx.compose.ui.semantics.Role
import androidx.compose.ui.semantics.contentDescription
import androidx.compose.ui.semantics.disabled
import androidx.compose.ui.semantics.role
import androidx.compose.ui.semantics.selected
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
import persona.core.contracts.SessionKey
import persona.core.contracts.api.SessionGitCheckState
import persona.core.contracts.api.SessionGitChecksRollupState
import persona.core.contracts.api.SessionGitMergeMethod
import persona.core.contracts.api.SessionGitPullRequest
import persona.core.contracts.api.SessionGitPullRequestState
import persona.core.contracts.api.SessionGitReviewDecision
import persona.core.contracts.api.SessionGitStashEntry
import persona.core.contracts.api.SessionGitStashOp
import persona.core.contracts.api.SessionGitStatus
import persona.core.contracts.api.SessionGitWriteErrorCode
import persona.spacepro.R
import persona.spacepro.state.SpatialGitPrMergeReadiness
import persona.spacepro.state.SpatialGitWriteFeedback
import persona.spacepro.state.SpatialGitWriteModel
import persona.spacepro.state.SpatialGitWriteNoticeKind
import persona.spacepro.state.SpatialSessionFilesState

internal enum class SpatialGitButtonTone {
    Neutral,
    Primary,
    DangerSubtle,
    DangerSolid,
}

/**
 * Spatial action pill for Git/Files controls. Uses native PICO [Button] while enabled, and a
 * bordered recessed pill while disabled so labels stay >= 4.5:1 legible in Light & Dark modes
 * instead of suffering PICO `Button(enabled = false)`'s aggressive double-dimmed alpha layer.
 */
@Composable
internal fun SpatialGitPillButton(
    label: String,
    onClick: () -> Unit,
    modifier: Modifier = Modifier,
    enabled: Boolean = true,
    tone: SpatialGitButtonTone = SpatialGitButtonTone.Neutral,
    selected: Boolean? = null,
) {
    val palette = LocalSpatialPalette.current
    val selectedStateLabel = stringResource(R.string.spacepro_state_selected)
    val selectionSemantics = if (selected != null) {
        Modifier.semantics {
            this.selected = selected
            if (selected) stateDescription = selectedStateLabel
        }
    } else {
        Modifier
    }
    if (enabled) {
        val containerColor = when (tone) {
            SpatialGitButtonTone.Neutral -> palette.controlFill
            SpatialGitButtonTone.Primary -> palette.accentFill
            SpatialGitButtonTone.DangerSubtle -> palette.dangerContainer
            SpatialGitButtonTone.DangerSolid -> palette.dangerAccent
        }
        val contentColor = when (tone) {
            SpatialGitButtonTone.Neutral -> palette.primaryInk
            SpatialGitButtonTone.Primary -> palette.onAccent
            SpatialGitButtonTone.DangerSubtle -> if (palette.isDark) Color(0xFFFFB4AE) else palette.dangerAccent
            SpatialGitButtonTone.DangerSolid -> palette.onDangerAccent
        }
        val subtleDangerBorder = if (tone == SpatialGitButtonTone.DangerSubtle) {
            Modifier.border(
                width = 1.dp,
                color = palette.dangerAccent.copy(alpha = if (palette.isDark) 0.5f else 0.3f),
                shape = RoundedCornerShape(SpatialTokens.PillRadius),
            )
        } else {
            Modifier
        }
        Button(
            onClick = onClick,
            size = ButtonDefaults.Regular,
            modifier = modifier
                .spatialCompactHitTarget()
                .then(subtleDangerBorder)
                .then(selectionSemantics),
            colors = ButtonDefaults.buttonColors(
                containerColor = containerColor,
                contentColor = contentColor,
            ),
        ) {
            Text(text = label, style = spatialMetaStyle(), color = contentColor, maxLines = 1)
        }
    } else {
        Box(
            modifier = modifier
                .spatialCompactHitTarget()
                .clip(RoundedCornerShape(SpatialTokens.PillRadius))
                .background(palette.controlFill.copy(alpha = if (palette.isDark) 0.45f else 0.55f))
                .border(1.dp, palette.subtleBorder, RoundedCornerShape(SpatialTokens.PillRadius))
                .semantics(mergeDescendants = true) {
                    role = Role.Button
                    disabled()
                    if (selected != null) {
                        this.selected = selected
                        if (selected) stateDescription = selectedStateLabel
                    }
                }
                .padding(horizontal = 16.dp, vertical = 10.dp),
            contentAlignment = Alignment.Center,
        ) {
            Text(
                text = label,
                style = spatialMetaStyle(),
                color = palette.secondaryInk,
                maxLines = 1,
            )
        }
    }
}

@Immutable
data class SessionGitWriteActions(
    val onDismissFeedback: (SessionKey) -> Unit,
    val onStageFiles: (SessionKey, List<String>, Boolean) -> Unit,
    val onStageAll: (SessionKey, Boolean) -> Unit,
    val onCommit: (SessionKey, String) -> Unit,
    val onPull: (SessionKey) -> Unit,
    val onPush: (SessionKey, Boolean) -> Unit,
    val onLoadBranches: (SessionKey) -> Unit,
    val onSwitchOrCreateBranch: (SessionKey, String, Boolean) -> Unit,
    val onLoadStashes: (SessionKey) -> Unit,
    val onPushStash: (SessionKey, String?) -> Unit,
    val onMutateStash: (SessionKey, SessionGitStashEntry, SessionGitStashOp) -> Unit,
    val onLoadPullRequest: (SessionKey) -> Unit,
    val onCreatePullRequest: (SessionKey, String, String, Boolean) -> Unit,
    val onMergePullRequest: (SessionKey, Int, SessionGitMergeMethod?, Boolean, Boolean) -> Unit,
)

@OptIn(ExperimentalLayoutApi::class)
@Composable
internal fun SpatialGitWriteToolbar(
    sessionKey: SessionKey,
    status: SessionGitStatus,
    filesState: SpatialSessionFilesState,
    branchesOpen: Boolean,
    prOpen: Boolean,
    onToggleBranches: () -> Unit,
    onTogglePr: () -> Unit,
    actions: SessionGitWriteActions,
) {
    val palette = LocalSpatialPalette.current
    val busy = filesState.gitWriteBusy || filesState.loading
    var confirmPush by remember(sessionKey, status.branch) { mutableStateOf(false) }
    LaunchedEffect(busy, status.ahead, status.upstream, status.gone) {
        if (busy || !SpatialGitWriteModel.canPush(status)) confirmPush = false
    }

    val canPull = !busy && !status.branch.isNullOrBlank() && !status.upstream.isNullOrBlank() && !status.gone
    val canPush = !busy && SpatialGitWriteModel.canPush(status)
    val needsUpstream = SpatialGitWriteModel.needsSetUpstream(status)

    Column(verticalArrangement = Arrangement.spacedBy(SpatialTokens.GapMin)) {
        FlowRow(
            modifier = Modifier.fillMaxWidth(),
            horizontalArrangement = Arrangement.spacedBy(SpatialTokens.GapCozy),
            verticalArrangement = Arrangement.spacedBy(SpatialTokens.GapCozy),
        ) {
            SpatialGitPillButton(
                label = if (status.behind > 0) {
                    stringResource(R.string.spacepro_git_pull_behind, status.behind)
                } else {
                    stringResource(R.string.spacepro_git_pull)
                },
                onClick = { actions.onPull(sessionKey) },
                enabled = canPull,
            )

            if (!confirmPush) {
                SpatialGitPillButton(
                    label = if (needsUpstream) {
                        stringResource(R.string.spacepro_git_push_publish)
                    } else if (status.ahead > 0) {
                        stringResource(R.string.spacepro_git_push_ahead, status.ahead)
                    } else {
                        stringResource(R.string.spacepro_git_push)
                    },
                    onClick = { confirmPush = true },
                    enabled = canPush,
                )
            }

            Button(
                onClick = onToggleBranches,
                size = ButtonDefaults.Regular,
                modifier = Modifier.spatialCompactHitTarget(),
                colors = ButtonDefaults.buttonColors(
                    containerColor = if (branchesOpen) palette.accentFill else palette.controlFill,
                    contentColor = if (branchesOpen) palette.onAccent else palette.primaryInk,
                ),
            ) {
                Text(
                    text = if (status.stashes > 0) {
                        stringResource(R.string.spacepro_git_branches_stashes_count, status.stashes)
                    } else {
                        stringResource(R.string.spacepro_git_branches_stashes)
                    },
                    style = spatialMetaStyle(),
                    maxLines = 1,
                )
            }

            Button(
                onClick = onTogglePr,
                size = ButtonDefaults.Regular,
                modifier = Modifier.spatialCompactHitTarget(),
                colors = ButtonDefaults.buttonColors(
                    containerColor = if (prOpen) palette.accentFill else palette.controlFill,
                    contentColor = if (prOpen) palette.onAccent else palette.primaryInk,
                ),
            ) {
                val loadedPr = filesState.gitPullRequest
                Text(
                    text = if (loadedPr != null) {
                        stringResource(R.string.spacepro_git_pr_number_tab, loadedPr.number)
                    } else {
                        stringResource(R.string.spacepro_git_pr_tab)
                    },
                    style = spatialMetaStyle(),
                    maxLines = 1,
                )
            }
        }

        if (confirmPush) {
            Row(
                modifier = Modifier
                    .fillMaxWidth()
                    .readingSurface(fill = palette.readingInset)
                    .border(1.dp, palette.subtleBorder, RoundedCornerShape(SpatialTokens.CardRadius))
                    .padding(horizontal = 16.dp, vertical = 12.dp),
                verticalAlignment = Alignment.CenterVertically,
                horizontalArrangement = Arrangement.spacedBy(SpatialTokens.DestructiveGap),
            ) {
                Text(
                    text = if (needsUpstream) {
                        stringResource(R.string.spacepro_git_push_confirm_upstream, status.branch.orEmpty())
                    } else {
                        stringResource(R.string.spacepro_git_push_confirm_prompt, status.branch.orEmpty())
                    },
                    style = spatialMetaStyle(),
                    color = palette.primaryInk,
                    modifier = Modifier.weight(1f),
                )
                Button(
                    onClick = { confirmPush = false },
                    size = ButtonDefaults.Regular,
                    modifier = Modifier.spatialCompactHitTarget(),
                    colors = ButtonDefaults.buttonColors(
                        containerColor = palette.controlFill,
                        contentColor = palette.primaryInk,
                    ),
                ) {
                    Text(stringResource(R.string.spacepro_cancel), style = spatialMetaStyle(), maxLines = 1)
                }
                SpatialGitPillButton(
                    label = stringResource(R.string.spacepro_git_push_confirm_cta),
                    onClick = {
                        confirmPush = false
                        actions.onPush(sessionKey, needsUpstream)
                    },
                    enabled = canPush,
                    tone = SpatialGitButtonTone.Primary,
                )
            }
        }
    }
}

@Composable
internal fun SpatialGitWriteFeedbackBanner(
    feedback: SpatialGitWriteFeedback,
    onDismiss: () -> Unit,
) {
    val palette = LocalSpatialPalette.current
    val noticeKind = feedback.noticeKind
    val isError = noticeKind == null
    val titleText = if (noticeKind == null) {
        localizedGitWriteError(feedback)
    } else {
        localizedGitWriteNotice(noticeKind)
    }
    val containerFill = if (isError) palette.dangerContainer else palette.readingInset
    val textColor = if (isError) palette.dangerAccent else palette.positiveText

    Row(
        modifier = Modifier
            .fillMaxWidth()
            .readingSurface(fill = containerFill)
            .border(1.dp, if (isError) palette.dangerAccent.copy(alpha = 0.45f) else palette.subtleBorder, RoundedCornerShape(SpatialTokens.CardRadius))
            .padding(horizontal = 16.dp, vertical = 12.dp),
        verticalAlignment = Alignment.CenterVertically,
        horizontalArrangement = Arrangement.spacedBy(SpatialTokens.GapCozy),
    ) {
        Column(
            modifier = Modifier.weight(1f),
            verticalArrangement = Arrangement.spacedBy(4.dp),
        ) {
            Text(
                text = titleText,
                style = spatialMetaStyle().copy(fontWeight = FontWeight.SemiBold),
                color = textColor,
            )
            if (!feedback.detail.isNullOrBlank() && feedback.detail != titleText) {
                Text(
                    text = feedback.detail,
                    style = spatialMetaStyle().copy(fontFamily = FontFamily.Monospace),
                    color = palette.secondaryInk,
                    maxLines = 3,
                    overflow = TextOverflow.Ellipsis,
                )
            }
            if (feedback.conflictFiles.isNotEmpty()) {
                Text(
                    text = feedback.conflictFiles.take(4).joinToString(" · "),
                    style = spatialMetaStyle().copy(fontFamily = FontFamily.Monospace),
                    color = palette.dangerAccent,
                    maxLines = 2,
                    overflow = TextOverflow.Ellipsis,
                )
            }
        }
        Button(
            onClick = onDismiss,
            size = ButtonDefaults.Regular,
            modifier = Modifier.spatialCompactHitTarget(),
            colors = ButtonDefaults.buttonColors(
                containerColor = palette.controlFill,
                contentColor = palette.primaryInk,
            ),
        ) {
            Text(stringResource(R.string.spacepro_close), style = spatialMetaStyle(), maxLines = 1)
        }
    }
}

@Composable
internal fun SpatialGitCommitComposerCard(
    sessionKey: SessionKey,
    status: SessionGitStatus,
    filesState: SpatialSessionFilesState,
    commitMessage: String,
    onCommitMessageChange: (String) -> Unit,
    actions: SessionGitWriteActions,
) {
    val palette = LocalSpatialPalette.current
    val stagedCount = remember(status.files) { SpatialGitWriteModel.stagedFileCount(status) }
    val allStaged = remember(status.files) { SpatialGitWriteModel.allFilesStaged(status) }
    val busy = filesState.gitWriteBusy || filesState.loading
    val commitPlaceholder = stringResource(R.string.spacepro_git_commit_placeholder)

    val canCommit = !busy && stagedCount > 0 && commitMessage.trim().isNotEmpty()
    val canToggleAll = !busy && status.files.isNotEmpty()

    Column(
        modifier = Modifier
            .fillMaxWidth()
            .readingSurface(fill = palette.readingInset)
            .border(1.dp, palette.subtleBorder, RoundedCornerShape(SpatialTokens.CardRadius))
            .padding(horizontal = 16.dp, vertical = 14.dp),
        verticalArrangement = Arrangement.spacedBy(SpatialTokens.GapCozy),
    ) {
        Row(
            modifier = Modifier.fillMaxWidth(),
            verticalAlignment = Alignment.CenterVertically,
            horizontalArrangement = Arrangement.spacedBy(SpatialTokens.GapCozy),
        ) {
            WorkbenchTag(
                label = pluralStringResource(R.plurals.spacepro_git_staged_count, stagedCount, stagedCount),
                accent = if (stagedCount > 0) palette.accent else palette.secondaryInk,
            )
            Box(modifier = Modifier.weight(1f))
            SpatialGitPillButton(
                label = stringResource(
                    if (allStaged) R.string.spacepro_git_unstage_all else R.string.spacepro_git_stage_all,
                ),
                onClick = { actions.onStageAll(sessionKey, allStaged) },
                enabled = canToggleAll,
            )
        }

        // Spatial commit message field (zero autoFocus)
        Row(
            modifier = Modifier.fillMaxWidth(),
            verticalAlignment = Alignment.CenterVertically,
            horizontalArrangement = Arrangement.spacedBy(SpatialTokens.GapCozy),
        ) {
            Box(
                modifier = Modifier
                    .weight(1f)
                    .defaultMinSize(minHeight = SpatialTokens.CompactHitMin)
                    .clip(RoundedCornerShape(SpatialTokens.ControlRadius))
                    .background(palette.cardSurface)
                    .border(1.dp, palette.subtleBorder, RoundedCornerShape(SpatialTokens.ControlRadius))
                    .padding(horizontal = 14.dp, vertical = 12.dp),
                contentAlignment = Alignment.CenterStart,
            ) {
                if (commitMessage.isEmpty()) {
                    Text(
                        text = commitPlaceholder,
                        style = spatialBodyStyle(),
                        color = palette.secondaryInk,
                        maxLines = 1,
                        overflow = TextOverflow.Ellipsis,
                    )
                }
                BasicTextField(
                    value = commitMessage,
                    onValueChange = onCommitMessageChange,
                    singleLine = true,
                    textStyle = spatialBodyStyle().copy(color = palette.primaryInk),
                    cursorBrush = SolidColor(palette.accent),
                    keyboardOptions = KeyboardOptions(imeAction = ImeAction.Done),
                    modifier = Modifier
                        .fillMaxWidth()
                        .semantics { contentDescription = commitPlaceholder },
                )
            }
            SpatialGitPillButton(
                label = stringResource(R.string.spacepro_git_commit_cta),
                onClick = { actions.onCommit(sessionKey, commitMessage) },
                enabled = canCommit,
                tone = SpatialGitButtonTone.Primary,
            )
        }
    }
}

@Composable
internal fun SpatialGitBranchesAndStashesCard(
    sessionKey: SessionKey,
    status: SessionGitStatus,
    filesState: SpatialSessionFilesState,
    newBranchName: String,
    onNewBranchNameChange: (String) -> Unit,
    actions: SessionGitWriteActions,
) {
    val palette = LocalSpatialPalette.current
    val busy = filesState.gitWriteBusy || filesState.loading
    var armedDropOid by remember(sessionKey) { mutableStateOf<String?>(null) }
    var showAllBranches by rememberSaveable(sessionKey.machineId, sessionKey.sessionId) { mutableStateOf(false) }
    var showAllStashes by rememberSaveable(sessionKey.machineId, sessionKey.sessionId) { mutableStateOf(false) }
    val newBranchPlaceholder = stringResource(R.string.spacepro_git_new_branch_placeholder)

    LaunchedEffect(filesState.gitStashes, busy) {
        if (busy) armedDropOid = null
    }

    val canCreateBranch = !busy && SpatialGitWriteModel.isValidBranchName(newBranchName)
    val orderedBranches = remember(filesState.gitBranches) {
        filesState.gitBranches.sortedByDescending { it.current }
    }
    val visibleBranches = if (showAllBranches) orderedBranches else orderedBranches.take(10)
    val visibleStashes = if (showAllStashes) filesState.gitStashes else filesState.gitStashes.take(8)

    Column(
        modifier = Modifier
            .fillMaxWidth()
            .readingSurface(fill = palette.readingInset)
            .border(1.dp, palette.subtleBorder, RoundedCornerShape(SpatialTokens.CardRadius))
            .padding(horizontal = 16.dp, vertical = 14.dp),
        verticalArrangement = Arrangement.spacedBy(SpatialTokens.GapCozy),
    ) {
        // Branches header
        Row(
            modifier = Modifier.fillMaxWidth(),
            verticalAlignment = Alignment.CenterVertically,
            horizontalArrangement = Arrangement.spacedBy(SpatialTokens.GapCozy),
        ) {
            Text(
                text = stringResource(R.string.spacepro_git_branches_title),
                style = spatialSubtitleStyle(),
                color = palette.primaryInk,
                modifier = Modifier.weight(1f),
            )
            SpatialGitPillButton(
                label = stringResource(R.string.spacepro_workbench_refresh),
                onClick = {
                    actions.onLoadBranches(sessionKey)
                    actions.onLoadStashes(sessionKey)
                },
                enabled = !filesState.gitBranchesLoading && !filesState.gitStashesLoading,
            )
        }

        // Create branch inline input (zero autoFocus)
        Row(
            modifier = Modifier.fillMaxWidth(),
            verticalAlignment = Alignment.CenterVertically,
            horizontalArrangement = Arrangement.spacedBy(SpatialTokens.GapCozy),
        ) {
            Box(
                modifier = Modifier
                    .weight(1f)
                    .defaultMinSize(minHeight = SpatialTokens.CompactHitMin)
                    .clip(RoundedCornerShape(SpatialTokens.ControlRadius))
                    .background(palette.cardSurface)
                    .border(1.dp, palette.subtleBorder, RoundedCornerShape(SpatialTokens.ControlRadius))
                    .padding(horizontal = 14.dp, vertical = 12.dp),
                contentAlignment = Alignment.CenterStart,
            ) {
                if (newBranchName.isEmpty()) {
                    Text(
                        text = newBranchPlaceholder,
                        style = spatialBodyStyle(),
                        color = palette.secondaryInk,
                        maxLines = 1,
                        overflow = TextOverflow.Ellipsis,
                    )
                }
                BasicTextField(
                    value = newBranchName,
                    onValueChange = onNewBranchNameChange,
                    singleLine = true,
                    textStyle = spatialBodyStyle().copy(fontFamily = FontFamily.Monospace, color = palette.primaryInk),
                    cursorBrush = SolidColor(palette.accent),
                    keyboardOptions = KeyboardOptions(imeAction = ImeAction.Done),
                    modifier = Modifier
                        .fillMaxWidth()
                        .semantics { contentDescription = newBranchPlaceholder },
                )
            }
            SpatialGitPillButton(
                label = stringResource(R.string.spacepro_git_create_branch_cta),
                onClick = { actions.onSwitchOrCreateBranch(sessionKey, newBranchName, true) },
                enabled = canCreateBranch,
                tone = SpatialGitButtonTone.Primary,
            )
        }

        if (filesState.gitBranchesLoading && orderedBranches.isEmpty()) {
            Text(
                text = stringResource(R.string.spacepro_git_branches_loading),
                style = spatialMetaStyle(),
                color = palette.secondaryInk,
            )
        } else if (orderedBranches.isEmpty()) {
            Text(
                text = stringResource(R.string.spacepro_git_branches_empty),
                style = spatialMetaStyle(),
                color = palette.secondaryInk,
            )
        } else {
            visibleBranches.forEach { branch ->
                Row(
                    modifier = Modifier
                        .fillMaxWidth()
                        .clip(RoundedCornerShape(SpatialTokens.ControlRadius))
                        .background(palette.cardSurface)
                        .border(1.dp, palette.subtleBorder, RoundedCornerShape(SpatialTokens.ControlRadius))
                        .padding(horizontal = 14.dp, vertical = 10.dp),
                    verticalAlignment = Alignment.CenterVertically,
                    horizontalArrangement = Arrangement.spacedBy(SpatialTokens.GapCozy),
                ) {
                    Column(
                        modifier = Modifier.weight(1f),
                        verticalArrangement = Arrangement.spacedBy(2.dp),
                    ) {
                        Row(
                            verticalAlignment = Alignment.CenterVertically,
                            horizontalArrangement = Arrangement.spacedBy(8.dp),
                        ) {
                            Text(
                                text = branch.name,
                                style = spatialBodyStyle().copy(
                                    fontFamily = FontFamily.Monospace,
                                    fontWeight = if (branch.current) FontWeight.SemiBold else FontWeight.Normal,
                                ),
                                color = if (branch.current) palette.strongAccentInk else palette.primaryInk,
                                maxLines = 1,
                                overflow = TextOverflow.Ellipsis,
                            )
                            if (branch.current) {
                                WorkbenchTag(
                                    label = stringResource(R.string.spacepro_git_branch_current),
                                    accent = palette.accent,
                                )
                            } else if (branch.remote) {
                                WorkbenchTag(
                                    label = stringResource(R.string.spacepro_git_branch_remote),
                                    accent = palette.secondaryInk,
                                )
                            }
                        }
                        if (branch.subject.isNotBlank()) {
                            Text(
                                text = branch.subject,
                                style = spatialMetaStyle(),
                                color = palette.secondaryInk,
                                maxLines = 1,
                                overflow = TextOverflow.Ellipsis,
                            )
                        }
                    }
                    if (!branch.current) {
                        val switchTarget = SpatialGitWriteModel.switchBranchTarget(branch.name, branch.remote)
                        SpatialGitPillButton(
                            label = stringResource(R.string.spacepro_git_branch_switch),
                            onClick = { actions.onSwitchOrCreateBranch(sessionKey, switchTarget, false) },
                            enabled = !busy,
                        )
                    }
                }
            }
            if (orderedBranches.size > 10) {
                SpatialGitPillButton(
                    label = if (showAllBranches) {
                        stringResource(R.string.spacepro_git_list_show_less)
                    } else {
                        stringResource(R.string.spacepro_git_list_show_all, orderedBranches.size)
                    },
                    onClick = { showAllBranches = !showAllBranches },
                )
            }
        }

        // Stashes section
        Row(
            modifier = Modifier.fillMaxWidth().padding(top = 6.dp),
            verticalAlignment = Alignment.CenterVertically,
            horizontalArrangement = Arrangement.spacedBy(SpatialTokens.GapCozy),
        ) {
            Text(
                text = stringResource(R.string.spacepro_git_stashes_title),
                style = spatialSubtitleStyle(),
                color = palette.primaryInk,
                modifier = Modifier.weight(1f),
            )
            val canPushStash = !busy && !filesState.gitStashesLoading && status.files.isNotEmpty()
            SpatialGitPillButton(
                label = stringResource(R.string.spacepro_git_stash_save),
                onClick = { actions.onPushStash(sessionKey, null) },
                enabled = canPushStash,
            )
        }

        if (filesState.gitStashesLoading && filesState.gitStashes.isEmpty()) {
            Text(
                text = stringResource(R.string.spacepro_git_stashes_loading),
                style = spatialMetaStyle(),
                color = palette.secondaryInk,
            )
        } else if (filesState.gitStashes.isEmpty()) {
            Text(
                text = stringResource(R.string.spacepro_git_stashes_empty),
                style = spatialMetaStyle(),
                color = palette.secondaryInk,
            )
        } else {
            visibleStashes.forEach { entry ->
                val stashKey = "${entry.index}:${entry.oid.orEmpty()}"
                val isDropArmed = armedDropOid == stashKey
                val canMutate = !busy && !filesState.gitStashesLoading && entry.hasIdentity
                Column(
                    modifier = Modifier
                        .fillMaxWidth()
                        .clip(RoundedCornerShape(SpatialTokens.ControlRadius))
                        .background(palette.cardSurface)
                        .border(1.dp, palette.subtleBorder, RoundedCornerShape(SpatialTokens.ControlRadius))
                        .padding(horizontal = 14.dp, vertical = 10.dp),
                    verticalArrangement = Arrangement.spacedBy(SpatialTokens.GapCozy),
                ) {
                    Row(
                        modifier = Modifier.fillMaxWidth(),
                        verticalAlignment = Alignment.CenterVertically,
                        horizontalArrangement = Arrangement.spacedBy(10.dp),
                    ) {
                        Text(
                            text = "stash@{${entry.index}}",
                            style = spatialMetaStyle().copy(fontFamily = FontFamily.Monospace, fontWeight = FontWeight.SemiBold),
                            color = palette.accent,
                            maxLines = 1,
                        )
                        Text(
                            text = entry.message.ifBlank { entry.oid.orEmpty().take(8) },
                            style = spatialBodyStyle(),
                            color = palette.primaryInk,
                            maxLines = 1,
                            overflow = TextOverflow.Ellipsis,
                            modifier = Modifier.weight(1f),
                        )
                    }
                    if (isDropArmed) {
                        Row(
                            modifier = Modifier.fillMaxWidth(),
                            verticalAlignment = Alignment.CenterVertically,
                            horizontalArrangement = Arrangement.spacedBy(SpatialTokens.DestructiveGap),
                        ) {
                            Text(
                                text = stringResource(R.string.spacepro_git_stash_drop_confirm_prompt, entry.index),
                                style = spatialMetaStyle(),
                                color = palette.dangerAccent,
                                modifier = Modifier.weight(1f),
                            )
                            Button(
                                onClick = { armedDropOid = null },
                                size = ButtonDefaults.Regular,
                                modifier = Modifier.spatialCompactHitTarget(),
                                colors = ButtonDefaults.buttonColors(
                                    containerColor = palette.controlFill,
                                    contentColor = palette.primaryInk,
                                ),
                            ) {
                                Text(stringResource(R.string.spacepro_cancel), style = spatialMetaStyle(), maxLines = 1)
                            }
                            SpatialGitPillButton(
                                label = stringResource(R.string.spacepro_git_stash_drop_confirm_cta),
                                onClick = {
                                    armedDropOid = null
                                    actions.onMutateStash(sessionKey, entry, SessionGitStashOp.DROP)
                                },
                                enabled = canMutate,
                                tone = SpatialGitButtonTone.DangerSolid,
                            )
                        }
                    } else {
                        Row(
                            horizontalArrangement = Arrangement.spacedBy(SpatialTokens.GapCozy),
                        ) {
                            SpatialGitPillButton(
                                label = stringResource(R.string.spacepro_git_stash_apply),
                                onClick = { actions.onMutateStash(sessionKey, entry, SessionGitStashOp.APPLY) },
                                enabled = canMutate,
                            )
                            SpatialGitPillButton(
                                label = stringResource(R.string.spacepro_git_stash_pop),
                                onClick = { actions.onMutateStash(sessionKey, entry, SessionGitStashOp.POP) },
                                enabled = canMutate,
                            )
                            SpatialGitPillButton(
                                label = stringResource(R.string.spacepro_git_stash_drop),
                                onClick = { armedDropOid = stashKey },
                                enabled = canMutate,
                                tone = SpatialGitButtonTone.DangerSubtle,
                            )
                        }
                    }
                }
            }
            if (filesState.gitStashes.size > 8) {
                SpatialGitPillButton(
                    label = if (showAllStashes) {
                        stringResource(R.string.spacepro_git_list_show_less)
                    } else {
                        stringResource(R.string.spacepro_git_list_show_all, filesState.gitStashes.size)
                    },
                    onClick = { showAllStashes = !showAllStashes },
                )
            }
        }
    }
}

@OptIn(ExperimentalLayoutApi::class)
@Composable
internal fun SpatialGitPullRequestCard(
    sessionKey: SessionKey,
    status: SessionGitStatus,
    filesState: SpatialSessionFilesState,
    createTitle: String,
    onCreateTitleChange: (String) -> Unit,
    createDraft: Boolean,
    onCreateDraftChange: (Boolean) -> Unit,
    mergeMethod: SessionGitMergeMethod,
    onMergeMethodChange: (SessionGitMergeMethod) -> Unit,
    actions: SessionGitWriteActions,
) {
    val palette = LocalSpatialPalette.current
    val busy = filesState.gitWriteBusy || filesState.loading
    val pr = filesState.gitPullRequest
    var confirmMerge by remember(sessionKey, pr?.number) { mutableStateOf(false) }
    var showAllChecks by rememberSaveable(sessionKey.machineId, sessionKey.sessionId, pr?.number ?: 0) { mutableStateOf(false) }
    var showAllThreads by rememberSaveable(sessionKey.machineId, sessionKey.sessionId, pr?.number ?: 0) { mutableStateOf(false) }
    val prTitlePlaceholder = stringResource(R.string.spacepro_git_pr_create_title_placeholder)

    LaunchedEffect(busy, pr?.state, pr?.autoMerge) {
        if (busy || pr?.state != SessionGitPullRequestState.OPEN) confirmMerge = false
    }

    Column(
        modifier = Modifier
            .fillMaxWidth()
            .readingSurface(fill = palette.readingInset)
            .border(1.dp, palette.subtleBorder, RoundedCornerShape(SpatialTokens.CardRadius))
            .padding(horizontal = 16.dp, vertical = 14.dp),
        verticalArrangement = Arrangement.spacedBy(SpatialTokens.GapCozy),
    ) {
        Row(
            modifier = Modifier.fillMaxWidth(),
            verticalAlignment = Alignment.CenterVertically,
            horizontalArrangement = Arrangement.spacedBy(SpatialTokens.GapCozy),
        ) {
            Text(
                text = stringResource(R.string.spacepro_git_pr_title),
                style = spatialSubtitleStyle(),
                color = palette.primaryInk,
                modifier = Modifier.weight(1f),
            )
            SpatialGitPillButton(
                label = stringResource(R.string.spacepro_workbench_refresh),
                onClick = { actions.onLoadPullRequest(sessionKey) },
                enabled = !filesState.gitPullRequestLoading,
            )
        }

        if (filesState.gitPullRequestLoading && pr == null) {
            Text(
                text = stringResource(R.string.spacepro_git_pr_loading),
                style = spatialMetaStyle(),
                color = palette.secondaryInk,
            )
            return
        }

        val prErr = filesState.gitPullRequestError
        if (prErr != null) {
            val prErrTitle = localizedGitWriteError(prErr)
            Column(verticalArrangement = Arrangement.spacedBy(4.dp)) {
                Text(
                    text = prErrTitle,
                    style = spatialMetaStyle(),
                    color = palette.dangerAccent,
                )
                if (!prErr.detail.isNullOrBlank() && prErr.detail != prErrTitle) {
                    Text(
                        text = prErr.detail,
                        style = spatialMetaStyle().copy(fontFamily = FontFamily.Monospace),
                        color = palette.secondaryInk,
                        maxLines = 3,
                        overflow = TextOverflow.Ellipsis,
                    )
                }
            }
        }

        if (pr == null) {
            if (prErr == null) {
                Text(
                    text = stringResource(R.string.spacepro_git_pr_none),
                    style = spatialMetaStyle(),
                    color = palette.secondaryInk,
                )
            }
            if (SpatialGitWriteModel.canCreatePullRequest(status)) {
                // Inline PR creation form (zero autoFocus)
                Box(
                    modifier = Modifier
                        .fillMaxWidth()
                        .defaultMinSize(minHeight = SpatialTokens.CompactHitMin)
                        .clip(RoundedCornerShape(SpatialTokens.ControlRadius))
                        .background(palette.cardSurface)
                        .border(1.dp, palette.subtleBorder, RoundedCornerShape(SpatialTokens.ControlRadius))
                        .padding(horizontal = 14.dp, vertical = 12.dp),
                    contentAlignment = Alignment.CenterStart,
                ) {
                    if (createTitle.isEmpty()) {
                        Text(
                            text = prTitlePlaceholder,
                            style = spatialBodyStyle(),
                            color = palette.secondaryInk,
                            maxLines = 1,
                            overflow = TextOverflow.Ellipsis,
                        )
                    }
                    BasicTextField(
                        value = createTitle,
                        onValueChange = onCreateTitleChange,
                        singleLine = true,
                        textStyle = spatialBodyStyle().copy(color = palette.primaryInk),
                        cursorBrush = SolidColor(palette.accent),
                        keyboardOptions = KeyboardOptions(imeAction = ImeAction.Done),
                        modifier = Modifier
                            .fillMaxWidth()
                            .semantics { contentDescription = prTitlePlaceholder },
                    )
                }
                Row(
                    modifier = Modifier.fillMaxWidth(),
                    verticalAlignment = Alignment.CenterVertically,
                    horizontalArrangement = Arrangement.spacedBy(SpatialTokens.GapCozy),
                ) {
                    Button(
                        onClick = { onCreateDraftChange(!createDraft) },
                        size = ButtonDefaults.Regular,
                        modifier = Modifier.spatialCompactHitTarget(),
                        colors = ButtonDefaults.buttonColors(
                            containerColor = if (createDraft) palette.accentFill else palette.controlFill,
                            contentColor = if (createDraft) palette.onAccent else palette.primaryInk,
                        ),
                    ) {
                        Text(stringResource(R.string.spacepro_git_pr_draft), style = spatialMetaStyle(), maxLines = 1)
                    }
                    Box(modifier = Modifier.weight(1f))
                    val canCreate = !busy && createTitle.trim().isNotEmpty()
                    SpatialGitPillButton(
                        label = stringResource(R.string.spacepro_git_pr_create_cta),
                        onClick = { actions.onCreatePullRequest(sessionKey, createTitle, "", createDraft) },
                        enabled = canCreate,
                        tone = SpatialGitButtonTone.Primary,
                    )
                }
            } else if (prErr == null) {
                Text(
                    text = stringResource(R.string.spacepro_git_pr_push_first),
                    style = spatialMetaStyle(),
                    color = palette.tertiaryInk,
                )
            }
            return
        }

        // Open/Closed/Merged PR Details
        Column(verticalArrangement = Arrangement.spacedBy(4.dp)) {
            Text(
                text = "#${pr.number} · ${pr.title.ifBlank { pr.head }}",
                style = spatialBodyStyle().copy(fontWeight = FontWeight.SemiBold),
                color = palette.primaryInk,
                maxLines = 2,
                overflow = TextOverflow.Ellipsis,
            )
            if (pr.head.isNotBlank() && pr.base.isNotBlank()) {
                Text(
                    text = "${pr.head} → ${pr.base}",
                    style = spatialMetaStyle().copy(fontFamily = FontFamily.Monospace),
                    color = palette.secondaryInk,
                    maxLines = 1,
                    overflow = TextOverflow.Ellipsis,
                )
            }
        }

        FlowRow(
            modifier = Modifier.fillMaxWidth(),
            horizontalArrangement = Arrangement.spacedBy(8.dp),
            verticalArrangement = Arrangement.spacedBy(6.dp),
        ) {
            val stateColor = when {
                pr.draft -> palette.secondaryInk
                pr.state == SessionGitPullRequestState.OPEN -> palette.unreadText
                pr.state == SessionGitPullRequestState.MERGED -> palette.accent
                pr.state == SessionGitPullRequestState.CLOSED -> palette.dangerAccent
                else -> palette.secondaryInk
            }
            WorkbenchTag(
                label = when {
                    pr.draft -> stringResource(R.string.spacepro_git_pr_state_draft)
                    pr.state == SessionGitPullRequestState.OPEN -> stringResource(R.string.spacepro_git_pr_state_open)
                    pr.state == SessionGitPullRequestState.MERGED -> stringResource(R.string.spacepro_git_pr_state_merged)
                    pr.state == SessionGitPullRequestState.CLOSED -> stringResource(R.string.spacepro_git_pr_state_closed)
                    else -> stringResource(R.string.spacepro_git_pr_state_unknown)
                },
                accent = stateColor,
            )
            pr.review?.takeIf { it != SessionGitReviewDecision.UNKNOWN }?.let { review ->
                val reviewColor = when (review) {
                    SessionGitReviewDecision.APPROVED -> palette.positiveText
                    SessionGitReviewDecision.CHANGES_REQUESTED -> palette.dangerAccent
                    else -> palette.workingText
                }
                WorkbenchTag(
                    label = when (review) {
                        SessionGitReviewDecision.APPROVED -> stringResource(R.string.spacepro_git_pr_review_approved)
                        SessionGitReviewDecision.CHANGES_REQUESTED -> stringResource(R.string.spacepro_git_pr_review_changes_requested)
                        else -> stringResource(R.string.spacepro_git_pr_review_required)
                    },
                    accent = reviewColor,
                )
            }
            pr.checksState?.takeIf { it != SessionGitChecksRollupState.UNKNOWN }?.let { checks ->
                val checkColor = when (checks) {
                    SessionGitChecksRollupState.PASSING -> palette.positiveText
                    SessionGitChecksRollupState.FAILING -> palette.dangerAccent
                    else -> palette.workingText
                }
                WorkbenchTag(
                    label = when (checks) {
                        SessionGitChecksRollupState.PASSING -> stringResource(R.string.spacepro_git_pr_checks_passing)
                        SessionGitChecksRollupState.FAILING -> stringResource(R.string.spacepro_git_pr_checks_failing)
                        else -> stringResource(R.string.spacepro_git_pr_checks_pending)
                    },
                    accent = checkColor,
                )
            }
            if (pr.autoMerge) {
                WorkbenchTag(
                    label = stringResource(R.string.spacepro_git_pr_auto_merge_on),
                    accent = palette.accent,
                )
            }
        }

        // CI checks breakdown
        if (pr.checks.isNotEmpty()) {
            val visibleChecks = if (showAllChecks) pr.checks else pr.checks.take(6)
            Column(verticalArrangement = Arrangement.spacedBy(6.dp)) {
                visibleChecks.forEach { check ->
                    val statusColor = when (check.state) {
                        SessionGitCheckState.PASS -> palette.positiveText
                        SessionGitCheckState.FAIL -> palette.dangerAccent
                        SessionGitCheckState.PENDING -> palette.workingText
                        else -> palette.tertiaryInk
                    }
                    val checkStateLabel = when (check.state) {
                        SessionGitCheckState.PASS -> stringResource(R.string.spacepro_git_pr_checks_passing)
                        SessionGitCheckState.FAIL -> stringResource(R.string.spacepro_git_pr_checks_failing)
                        SessionGitCheckState.PENDING -> stringResource(R.string.spacepro_git_pr_checks_pending)
                        else -> stringResource(R.string.spacepro_git_pr_state_unknown)
                    }
                    Row(
                        modifier = Modifier
                            .fillMaxWidth()
                            .clip(RoundedCornerShape(SpatialTokens.ControlRadius))
                            .background(palette.cardSurface)
                            .semantics(mergeDescendants = true) {
                                stateDescription = checkStateLabel
                            }
                            .padding(horizontal = 12.dp, vertical = 8.dp),
                        verticalAlignment = Alignment.CenterVertically,
                        horizontalArrangement = Arrangement.spacedBy(10.dp),
                    ) {
                        Text(
                            text = when (check.state) {
                                SessionGitCheckState.PASS -> "✓"
                                SessionGitCheckState.FAIL -> "✕"
                                SessionGitCheckState.PENDING -> "…"
                                else -> "–"
                            },
                            style = spatialMetaStyle().copy(fontWeight = FontWeight.Bold),
                            color = statusColor,
                        )
                        Text(
                            text = check.name,
                            style = spatialMetaStyle(),
                            color = palette.primaryInk,
                            maxLines = 1,
                            overflow = TextOverflow.Ellipsis,
                            modifier = Modifier.weight(1f),
                        )
                    }
                }
                if (pr.checks.size > 6) {
                    SpatialGitPillButton(
                        label = if (showAllChecks) {
                            stringResource(R.string.spacepro_git_list_show_less)
                        } else {
                            stringResource(R.string.spacepro_git_list_show_all, pr.checks.size)
                        },
                        onClick = { showAllChecks = !showAllChecks },
                    )
                }
            }
        }

        // Unresolved review threads
        if (pr.threads.isNotEmpty()) {
            val defaultReviewLoc = stringResource(R.string.spacepro_git_pr_thread_review)
            val visibleThreads = if (showAllThreads) pr.threads else pr.threads.take(4)
            Text(
                text = pluralStringResource(R.plurals.spacepro_git_pr_threads_count, pr.threads.size, pr.threads.size),
                style = spatialMetaStyle().copy(fontWeight = FontWeight.SemiBold),
                color = palette.secondaryInk,
            )
            visibleThreads.forEach { thread ->
                val loc = buildString {
                    append(thread.path.ifBlank { defaultReviewLoc })
                    thread.line?.let { append(":$it") }
                }
                val firstComment = thread.comments.firstOrNull()
                val body = SpatialGitWriteModel.redactOutputDetail(firstComment?.body)
                Column(
                    modifier = Modifier
                        .fillMaxWidth()
                        .clip(RoundedCornerShape(SpatialTokens.ControlRadius))
                        .background(palette.cardSurface)
                        .border(1.dp, palette.subtleBorder, RoundedCornerShape(SpatialTokens.ControlRadius))
                        .padding(horizontal = 12.dp, vertical = 10.dp),
                    verticalArrangement = Arrangement.spacedBy(4.dp),
                ) {
                    Text(
                        text = listOfNotNull(loc, firstComment?.author?.takeIf(String::isNotBlank)).joinToString(" · "),
                        style = spatialMetaStyle().copy(fontFamily = FontFamily.Monospace, fontWeight = FontWeight.SemiBold),
                        color = palette.accent,
                        maxLines = 1,
                        overflow = TextOverflow.Ellipsis,
                    )
                    if (!body.isNullOrBlank()) {
                        Text(
                            text = body,
                            style = spatialMetaStyle(),
                            color = palette.primaryInk,
                            maxLines = 3,
                            overflow = TextOverflow.Ellipsis,
                        )
                    }
                }
            }
            if (pr.threads.size > 4) {
                SpatialGitPillButton(
                    label = if (showAllThreads) {
                        stringResource(R.string.spacepro_git_list_show_less)
                    } else {
                        stringResource(R.string.spacepro_git_list_show_all, pr.threads.size)
                    },
                    onClick = { showAllThreads = !showAllThreads },
                )
            }
        }

        // Merge controls (capability-gated, 2-step confirmation)
        val readiness = remember(pr) { SpatialGitWriteModel.mergeReadiness(pr) }
        if (pr.state == SessionGitPullRequestState.OPEN && !pr.draft) {
            if (readiness == SpatialGitPrMergeReadiness.Conflict) {
                Text(
                    text = stringResource(R.string.spacepro_git_pr_merge_conflict),
                    style = spatialMetaStyle(),
                    color = palette.dangerAccent,
                )
            } else if (pr.autoMerge) {
                SpatialGitPillButton(
                    label = stringResource(R.string.spacepro_git_pr_auto_merge_disable),
                    onClick = { actions.onMergePullRequest(sessionKey, pr.number, null, false, true) },
                    enabled = !busy,
                )
            } else {
                val isAutoLater = readiness == SpatialGitPrMergeReadiness.Later
                Row(
                    modifier = Modifier
                        .adaptiveGlassSurface(fill = palette.controlFill, rim = palette.rimLight, radius = SpatialTokens.PillRadius)
                        .padding(3.dp),
                    horizontalArrangement = Arrangement.spacedBy(4.dp),
                ) {
                    SpatialSegment(
                        label = stringResource(R.string.spacepro_git_pr_method_squash),
                        selected = mergeMethod == SessionGitMergeMethod.SQUASH,
                        onClick = { onMergeMethodChange(SessionGitMergeMethod.SQUASH) },
                    )
                    SpatialSegment(
                        label = stringResource(R.string.spacepro_git_pr_method_merge),
                        selected = mergeMethod == SessionGitMergeMethod.MERGE,
                        onClick = { onMergeMethodChange(SessionGitMergeMethod.MERGE) },
                    )
                    SpatialSegment(
                        label = stringResource(R.string.spacepro_git_pr_method_rebase),
                        selected = mergeMethod == SessionGitMergeMethod.REBASE,
                        onClick = { onMergeMethodChange(SessionGitMergeMethod.REBASE) },
                    )
                }
                if (confirmMerge) {
                    Row(
                        modifier = Modifier.fillMaxWidth(),
                        verticalAlignment = Alignment.CenterVertically,
                        horizontalArrangement = Arrangement.spacedBy(SpatialTokens.DestructiveGap),
                    ) {
                        Text(
                            text = stringResource(
                                if (isAutoLater) R.string.spacepro_git_pr_auto_merge_confirm_prompt else R.string.spacepro_git_pr_merge_confirm_prompt,
                                pr.number,
                            ),
                            style = spatialMetaStyle(),
                            color = palette.primaryInk,
                            modifier = Modifier.weight(1f),
                        )
                        Button(
                            onClick = { confirmMerge = false },
                            size = ButtonDefaults.Regular,
                            modifier = Modifier.spatialCompactHitTarget(),
                            colors = ButtonDefaults.buttonColors(
                                containerColor = palette.controlFill,
                                contentColor = palette.primaryInk,
                            ),
                        ) {
                            Text(stringResource(R.string.spacepro_cancel), style = spatialMetaStyle(), maxLines = 1)
                        }
                        SpatialGitPillButton(
                            label = stringResource(
                                if (isAutoLater) R.string.spacepro_git_pr_auto_merge_cta else R.string.spacepro_git_pr_merge_confirm_cta,
                            ),
                            onClick = {
                                confirmMerge = false
                                actions.onMergePullRequest(sessionKey, pr.number, mergeMethod, isAutoLater, false)
                            },
                            enabled = !busy,
                            tone = SpatialGitButtonTone.Primary,
                        )
                    }
                } else {
                    SpatialGitPillButton(
                        label = stringResource(
                            if (isAutoLater) R.string.spacepro_git_pr_auto_merge_cta else R.string.spacepro_git_pr_merge_cta,
                        ),
                        onClick = { confirmMerge = true },
                        enabled = !busy,
                        tone = SpatialGitButtonTone.Primary,
                    )
                }
            }
        }
    }
}

@Composable
private fun localizedGitWriteNotice(kind: SpatialGitWriteNoticeKind): String = when (kind) {
    SpatialGitWriteNoticeKind.Committed -> stringResource(R.string.spacepro_git_notice_committed)
    SpatialGitWriteNoticeKind.Pulled -> stringResource(R.string.spacepro_git_notice_pulled)
    SpatialGitWriteNoticeKind.PullUpToDate -> stringResource(R.string.spacepro_git_notice_pull_up_to_date)
    SpatialGitWriteNoticeKind.Pushed -> stringResource(R.string.spacepro_git_notice_pushed)
    SpatialGitWriteNoticeKind.SwitchedBranch -> stringResource(R.string.spacepro_git_notice_switched_branch)
    SpatialGitWriteNoticeKind.CreatedBranch -> stringResource(R.string.spacepro_git_notice_created_branch)
    SpatialGitWriteNoticeKind.Stashed -> stringResource(R.string.spacepro_git_notice_stashed)
    SpatialGitWriteNoticeKind.AppliedStash -> stringResource(R.string.spacepro_git_notice_stash_applied)
    SpatialGitWriteNoticeKind.PoppedStash -> stringResource(R.string.spacepro_git_notice_stash_popped)
    SpatialGitWriteNoticeKind.DroppedStash -> stringResource(R.string.spacepro_git_notice_stash_dropped)
    SpatialGitWriteNoticeKind.CreatedPullRequest -> stringResource(R.string.spacepro_git_notice_pr_created)
    SpatialGitWriteNoticeKind.MergedPullRequest -> stringResource(R.string.spacepro_git_notice_pr_merged)
    SpatialGitWriteNoticeKind.AutoMergeEnabled -> stringResource(R.string.spacepro_git_notice_pr_auto_merge_on)
    SpatialGitWriteNoticeKind.AutoMergeDisabled -> stringResource(R.string.spacepro_git_notice_pr_auto_merge_off)
}

@Composable
private fun localizedGitWriteError(feedback: SpatialGitWriteFeedback): String {
    if (feedback.readOnly403) return stringResource(R.string.spacepro_git_err_read_only)
    if (feedback.hubUnsupported) return stringResource(R.string.spacepro_git_err_unsupported)
    val mapped = when (feedback.errorCode) {
        SessionGitWriteErrorCode.GIT_NOT_REPO -> R.string.spacepro_files_not_repo
        SessionGitWriteErrorCode.GIT_DETACHED -> R.string.spacepro_git_err_detached
        SessionGitWriteErrorCode.GIT_NOTHING_STAGED -> R.string.spacepro_git_err_nothing_staged
        SessionGitWriteErrorCode.GIT_HOOK_FAILED -> R.string.spacepro_git_err_hook_failed
        SessionGitWriteErrorCode.GIT_IDENTITY -> R.string.spacepro_git_err_identity
        SessionGitWriteErrorCode.GIT_NO_UPSTREAM -> R.string.spacepro_git_err_no_upstream
        SessionGitWriteErrorCode.GIT_NO_REMOTE -> R.string.spacepro_git_err_no_remote
        SessionGitWriteErrorCode.GIT_PUSH_REJECTED -> R.string.spacepro_git_err_push_rejected
        SessionGitWriteErrorCode.GIT_AUTH -> R.string.spacepro_git_err_auth
        SessionGitWriteErrorCode.GIT_CONFLICT -> R.string.spacepro_git_err_conflict
        SessionGitWriteErrorCode.GIT_BUSY -> R.string.spacepro_git_err_busy
        SessionGitWriteErrorCode.GIT_NO_BRANCH -> R.string.spacepro_git_err_no_branch
        SessionGitWriteErrorCode.GIT_NO_STASH -> R.string.spacepro_git_err_no_stash
        SessionGitWriteErrorCode.GIT_STASH_STALE -> R.string.spacepro_git_err_stash_stale
        SessionGitWriteErrorCode.GIT_STASH_UNSUPPORTED -> R.string.spacepro_git_err_stash_unsupported
        SessionGitWriteErrorCode.GIT_STASH_CONFLICTED -> R.string.spacepro_git_err_stash_conflicted
        SessionGitWriteErrorCode.GIT_NOT_PUSHED -> R.string.spacepro_git_pr_push_first
        SessionGitWriteErrorCode.GIT_NO_PR -> R.string.spacepro_git_pr_none
        SessionGitWriteErrorCode.GIT_NOT_GITHUB -> R.string.spacepro_git_err_not_github
        SessionGitWriteErrorCode.NO_GH -> R.string.spacepro_git_err_no_gh
        SessionGitWriteErrorCode.NOT_SIGNED_IN -> R.string.spacepro_git_err_not_signed_in
        SessionGitWriteErrorCode.NODE_OUTDATED -> R.string.spacepro_git_err_node_outdated
        SessionGitWriteErrorCode.GIT_FAILED, SessionGitWriteErrorCode.UNKNOWN, null -> null
    }
    if (mapped != null) return stringResource(mapped)
    val raw = feedback.detail ?: feedback.errorRaw
    return if (!raw.isNullOrBlank()) localizedNotice(raw) else stringResource(R.string.spacepro_git_err_failed)
}
