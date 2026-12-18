package persona.spacepro.ui

import androidx.compose.animation.AnimatedVisibility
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
import androidx.compose.foundation.layout.height
import androidx.compose.foundation.layout.padding
import androidx.compose.foundation.layout.width
import androidx.compose.foundation.shape.RoundedCornerShape
import androidx.compose.foundation.text.BasicTextField
import androidx.compose.foundation.text.KeyboardActions
import androidx.compose.foundation.text.KeyboardOptions
import androidx.compose.runtime.Composable
import androidx.compose.runtime.LaunchedEffect
import androidx.compose.runtime.getValue
import androidx.compose.runtime.mutableLongStateOf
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
import androidx.compose.ui.semantics.contentDescription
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
import persona.core.contracts.Machine
import persona.core.contracts.Session
import persona.core.contracts.SessionKey
import persona.spacepro.R
import persona.spacepro.state.SpatialAgentLifecycleModel
import persona.spacepro.state.SpatialAgentLifecycleState
import persona.spacepro.state.SpatialUiState

/** Action callbacks for Wave 14 native Agent session lifecycle operations (strictly Agents surfaces). */
class AgentLifecycleActions(
    val onTogglePin: (SessionKey) -> Unit = {},
    val onToggleMute: (SessionKey) -> Unit = {},
    val onRename: (SessionKey, String) -> Unit = { _, _ -> },
    val onFork: (SessionKey) -> Unit = {},
    val onArchive: (SessionKey) -> Unit = {},
    val onCloseSession: (SessionKey) -> Unit = {},
    val onDeleteSession: (SessionKey) -> Unit = {},
    val onRefreshArchived: () -> Unit = {},
    val onRestoreArchived: (SessionKey) -> Unit = {},
    val onRefreshSnapshot: (SessionKey) -> Unit = {},
    val onDismissError: (SessionKey) -> Unit = {},
)

private enum class DestructiveAgentAction { Close, Delete }

/** Calm header toggle button exposing the inline Agent session lifecycle tray (Agents-only, Super Rule 4). */
@Composable
internal fun SpatialAgentLifecycleHeaderAction(
    session: Session?,
    expanded: Boolean,
    onToggleExpanded: () -> Unit,
) {
    if (session == null || session.assistant || session.archived) return
    val palette = LocalSpatialPalette.current
    val expandedLabel = stringResource(R.string.spacepro_state_expanded)
    val collapsedLabel = stringResource(R.string.spacepro_state_collapsed)
    val toggleExpanded: () -> Unit = onToggleExpanded
    Button(
        onClick = toggleExpanded,
        size = ButtonDefaults.Regular,
        modifier = Modifier
            .spatialCompactHitTarget()
            .semantics { stateDescription = if (expanded) expandedLabel else collapsedLabel },
        colors = ButtonDefaults.buttonColors(
            containerColor = if (expanded) palette.accent else palette.controlFill,
            contentColor = if (expanded) Color.White else palette.primaryInk,
        ),
    ) {
        Text(
            text = stringResource(R.string.spacepro_agent_actions),
            style = spatialMetaStyle(),
            maxLines = 1,
        )
    }
}

/**
 * Single-layer Cloud Crystal session lifecycle tray for Agent Inspector and Detached Agent windows:
 * Pin/Mute, inline Rename (zero autoFocus), Branch chat (Fork), Archive, and strictly 2-step confirmed
 * Close/Delete separated by an unclickable >= 24 dp spatial dead-zone.
 */
@OptIn(ExperimentalLayoutApi::class)
@Composable
internal fun SpatialAgentLifecycleTray(
    expanded: Boolean,
    state: SpatialUiState,
    session: Session?,
    actions: AgentLifecycleActions,
    modifier: Modifier = Modifier,
) {
    val palette = LocalSpatialPalette.current
    val reduceMotion = LocalSpatialReduceMotion.current
    val confirmHaptic = rememberSpatialConfirmHaptic()
    val playSound = rememberSpatialAudioFeedback()
    val lifecycle = state.agentLifecycle
    val sessionKey = session?.key

    var renaming by remember(sessionKey) { mutableStateOf(false) }
    var renameDraft by remember(sessionKey) { mutableStateOf("") }
    var pendingDestructive by remember(sessionKey) { mutableStateOf<DestructiveAgentAction?>(null) }
    val sessionSuccessSeq = lifecycle.successSeqFor(sessionKey)
    var lastSuccessSeq by remember(sessionKey) { mutableLongStateOf(sessionSuccessSeq) }

    LaunchedEffect(expanded) {
        if (!expanded) {
            renaming = false
            pendingDestructive = null
        }
    }

    LaunchedEffect(sessionKey, sessionSuccessSeq) {
        if (sessionSuccessSeq > lastSuccessSeq) {
            lastSuccessSeq = sessionSuccessSeq
            playSound(SpatialSoundCue.Success)
            renaming = false
            pendingDestructive = null
        } else if (sessionSuccessSeq < lastSuccessSeq) {
            lastSuccessSeq = sessionSuccessSeq
            renaming = false
            pendingDestructive = null
        }
    }

    val eligible = expanded && session != null && !session.assistant && !session.archived
    AnimatedVisibility(
        visible = eligible,
        enter = SpatialMotion.revealEnter(reduceMotion),
        exit = SpatialMotion.revealExit(reduceMotion),
        modifier = modifier,
    ) {
        val currentSession = session ?: return@AnimatedVisibility
        val key = currentSession.key
        val busy = lifecycle.isBusy(key)
        val pinned = lifecycle.isPinned(currentSession)
        val muted = lifecycle.isMuted(currentSession)
        // Exact parity with Android Agents: ANY pending interaction (including supervisor-held/mirror) blocks archive.
        val hasPending = state.pendingInteractions.any { it.sessionKey == key }
        val canRename = SpatialAgentLifecycleModel.canRename(currentSession)
        val canFork = SpatialAgentLifecycleModel.canFork(currentSession)
        val canArchive = SpatialAgentLifecycleModel.canArchive(
            session = currentSession,
            archivesSupported = lifecycle.archivesSupported,
            hasPendingInteraction = hasPending,
        )
        val canClose = SpatialAgentLifecycleModel.canClose(currentSession)
        val canDelete = SpatialAgentLifecycleModel.canDelete(currentSession)
        val renameUncertain = lifecycle.isUncertain(SpatialAgentLifecycleModel.OP_RENAME, key)
        val forkUncertain = lifecycle.isUncertain(SpatialAgentLifecycleModel.OP_FORK, key)
        val archiveUncertain = lifecycle.isUncertain(SpatialAgentLifecycleModel.OP_ARCHIVE, key)
        val closeUncertain = lifecycle.isUncertain(SpatialAgentLifecycleModel.OP_CLOSE, key)
        val deleteUncertain = lifecycle.isUncertain(SpatialAgentLifecycleModel.OP_DELETE, key)
        val sessionError = lifecycle.errorFor(key)

        Column(
            modifier = Modifier
                .fillMaxWidth()
                .padding(horizontal = 20.dp)
                .clip(RoundedCornerShape(SpatialTokens.CardRadius))
                .background(palette.readingInset)
                .border(1.dp, palette.subtleBorder, RoundedCornerShape(SpatialTokens.CardRadius))
                .padding(16.dp),
            verticalArrangement = Arrangement.spacedBy(SpatialTokens.GapMin),
        ) {
            FlowRow(
                horizontalArrangement = Arrangement.spacedBy(SpatialTokens.GapMin),
                verticalArrangement = Arrangement.spacedBy(SpatialTokens.GapMin),
            ) {
                run {
                    val confirm: () -> Unit = {
                        confirmHaptic()
                        playSound(if (pinned) SpatialSoundCue.Off else SpatialSoundCue.On)
                        actions.onTogglePin(key)
                    }
                    Button(
                        onClick = confirm,
                        enabled = !busy,
                        size = ButtonDefaults.Regular,
                        modifier = Modifier.spatialCompactHitTarget(),
                        colors = ButtonDefaults.buttonColors(
                            containerColor = if (pinned) palette.accent else palette.controlFill,
                            contentColor = if (pinned) Color.White else palette.primaryInk,
                        ),
                    ) {
                        Text(
                            text = stringResource(if (pinned) R.string.spacepro_agent_unpin else R.string.spacepro_agent_pin),
                            style = spatialMetaStyle(),
                            maxLines = 1,
                        )
                    }
                }

                run {
                    val confirm: () -> Unit = {
                        confirmHaptic()
                        playSound(if (muted) SpatialSoundCue.On else SpatialSoundCue.Off)
                        actions.onToggleMute(key)
                    }
                    Button(
                        onClick = confirm,
                        enabled = !busy,
                        size = ButtonDefaults.Regular,
                        modifier = Modifier.spatialCompactHitTarget(),
                        colors = ButtonDefaults.buttonColors(
                            containerColor = if (muted) palette.cautionContainer else palette.controlFill,
                            contentColor = if (muted) palette.cautionText else palette.primaryInk,
                        ),
                    ) {
                        Text(
                            text = stringResource(if (muted) R.string.spacepro_agent_unmute else R.string.spacepro_agent_mute),
                            style = spatialMetaStyle(),
                            maxLines = 1,
                        )
                    }
                }

                if (canRename) {
                    val expand: () -> Unit = {
                        pendingDestructive = null
                        val next = !renaming
                        renaming = next
                        if (next) {
                            renameDraft = lifecycle.effectiveSession(currentSession).displayTitle
                        }
                    }
                    Button(
                        onClick = expand,
                        enabled = !busy && !renameUncertain,
                        size = ButtonDefaults.Regular,
                        modifier = Modifier.spatialCompactHitTarget(),
                        colors = ButtonDefaults.buttonColors(
                            containerColor = if (renaming) palette.accent else palette.controlFill,
                            contentColor = if (renaming) Color.White else palette.primaryInk,
                        ),
                    ) {
                        Text(
                            text = stringResource(R.string.spacepro_agent_rename),
                            style = spatialMetaStyle(),
                            maxLines = 1,
                        )
                    }
                }

                if (canFork) {
                    val confirm: () -> Unit = {
                        confirmHaptic()
                        actions.onFork(key)
                    }
                    Button(
                        onClick = confirm,
                        enabled = !busy && !forkUncertain,
                        size = ButtonDefaults.Regular,
                        modifier = Modifier.spatialCompactHitTarget(),
                        colors = ButtonDefaults.buttonColors(
                            containerColor = palette.controlFill,
                            contentColor = palette.primaryInk,
                        ),
                    ) {
                        Text(
                            text = stringResource(R.string.spacepro_agent_fork),
                            style = spatialMetaStyle(),
                            maxLines = 1,
                        )
                    }
                }

                if (canArchive) {
                    val confirm: () -> Unit = {
                        confirmHaptic()
                        actions.onArchive(key)
                    }
                    Button(
                        onClick = confirm,
                        enabled = !busy && !archiveUncertain,
                        size = ButtonDefaults.Regular,
                        modifier = Modifier.spatialCompactHitTarget(),
                        colors = ButtonDefaults.buttonColors(
                            containerColor = palette.controlFill,
                            contentColor = palette.primaryInk,
                        ),
                    ) {
                        Text(
                            text = stringResource(R.string.spacepro_agent_archive),
                            style = spatialMetaStyle(),
                            maxLines = 1,
                        )
                    }
                }
            }

            if (renaming && canRename) {
                val placeholder = stringResource(R.string.spacepro_agent_rename_placeholder)
                val effectiveTitle = lifecycle.effectiveSession(currentSession).title
                val trimmed = renameDraft.trim()
                val canSaveRename = trimmed.isNotEmpty() && trimmed != effectiveTitle && !busy && !renameUncertain
                val confirm: () -> Unit = {
                    if (canSaveRename) {
                        confirmHaptic()
                        actions.onRename(key, trimmed)
                    }
                }
                val cancel: () -> Unit = { renaming = false }
                Row(
                    modifier = Modifier.fillMaxWidth(),
                    verticalAlignment = Alignment.CenterVertically,
                    horizontalArrangement = Arrangement.spacedBy(SpatialTokens.GapMin),
                ) {
                    BasicTextField(
                        value = renameDraft,
                        onValueChange = { renameDraft = it },
                        enabled = !busy,
                        singleLine = true,
                        textStyle = spatialBodyStyle().copy(color = PicoTheme.colorScheme.labelPrimary),
                        cursorBrush = SolidColor(palette.accent),
                        keyboardOptions = KeyboardOptions(imeAction = ImeAction.Done),
                        keyboardActions = KeyboardActions(onDone = { if (canSaveRename) confirm() }),
                        modifier = Modifier
                            .weight(1f)
                            .defaultMinSize(minHeight = SpatialTokens.CompactHitMin)
                            .clip(RoundedCornerShape(SpatialTokens.ControlRadius))
                            .background(palette.canvasSurface)
                            .border(1.dp, palette.subtleBorder, RoundedCornerShape(SpatialTokens.ControlRadius))
                            .semantics { contentDescription = placeholder },
                        decorationBox = { innerTextField ->
                            Box(
                                modifier = Modifier
                                    .fillMaxWidth()
                                    .defaultMinSize(minHeight = SpatialTokens.CompactHitMin)
                                    .padding(horizontal = 12.dp, vertical = 10.dp),
                                contentAlignment = Alignment.CenterStart,
                            ) {
                                if (renameDraft.isEmpty()) {
                                    Text(
                                        text = placeholder,
                                        style = spatialMetaStyle(),
                                        color = PicoTheme.colorScheme.labelTertiary,
                                        maxLines = 1,
                                    )
                                }
                                innerTextField()
                            }
                        },
                    )
                    Button(
                        onClick = confirm,
                        enabled = canSaveRename,
                        size = ButtonDefaults.Regular,
                        modifier = Modifier.spatialCompactHitTarget(),
                        colors = ButtonDefaults.buttonColors(
                            containerColor = palette.accent,
                            contentColor = Color.White,
                        ),
                    ) {
                        Text(
                            text = stringResource(R.string.spacepro_agent_rename_save),
                            style = spatialMetaStyle(),
                            maxLines = 1,
                        )
                    }
                    Button(
                        onClick = cancel,
                        enabled = !busy,
                        size = ButtonDefaults.Regular,
                        modifier = Modifier.spatialCompactHitTarget(),
                        colors = ButtonDefaults.buttonColors(
                            containerColor = palette.controlFill,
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

            if (canClose || canDelete) {
                // Unclickable >= 24 dp dead-zone separating safe controls from destructive session actions.
                Spacer(Modifier.height(SpatialTokens.DestructiveGap - SpatialTokens.GapMin))
                val armed = pendingDestructive
                if (armed == null) {
                    Row(
                        modifier = Modifier.fillMaxWidth(),
                        verticalAlignment = Alignment.CenterVertically,
                    ) {
                        if (canClose) {
                            val close: () -> Unit = {
                                renaming = false
                                pendingDestructive = DestructiveAgentAction.Close
                            }
                            Button(
                                onClick = close,
                                enabled = !busy && !closeUncertain,
                                size = ButtonDefaults.Regular,
                                modifier = Modifier.spatialCompactHitTarget(),
                                colors = ButtonDefaults.buttonColors(
                                    containerColor = palette.dangerContainer,
                                    contentColor = palette.dangerAccent,
                                ),
                            ) {
                                Text(
                                    text = stringResource(R.string.spacepro_agent_close),
                                    style = spatialMetaStyle(),
                                    maxLines = 1,
                                )
                            }
                        }
                        if (canClose && canDelete) {
                            Spacer(Modifier.width(SpatialTokens.DestructiveGap))
                        }
                        if (canDelete) {
                            val dismiss: () -> Unit = {
                                renaming = false
                                pendingDestructive = DestructiveAgentAction.Delete
                            }
                            Button(
                                onClick = dismiss,
                                enabled = !busy && !deleteUncertain,
                                size = ButtonDefaults.Regular,
                                modifier = Modifier.spatialCompactHitTarget(),
                                colors = ButtonDefaults.buttonColors(
                                    containerColor = palette.dangerContainer,
                                    contentColor = palette.dangerAccent,
                                ),
                            ) {
                                Text(
                                    text = stringResource(R.string.spacepro_agent_delete),
                                    style = spatialMetaStyle(),
                                    maxLines = 1,
                                )
                            }
                        }
                    }
                } else {
                    val isDelete = armed == DestructiveAgentAction.Delete
                    Column(
                        modifier = Modifier
                            .fillMaxWidth()
                            .clip(RoundedCornerShape(SpatialTokens.ControlRadius))
                            .background(palette.dangerContainer)
                            .border(1.dp, palette.subtleBorder, RoundedCornerShape(SpatialTokens.ControlRadius))
                            .padding(14.dp),
                        verticalArrangement = Arrangement.spacedBy(SpatialTokens.GapCozy),
                    ) {
                        Text(
                            text = stringResource(
                                if (isDelete) R.string.spacepro_agent_delete_confirm_title
                                else R.string.spacepro_agent_close_confirm_title,
                            ),
                            style = spatialMetaStyle().copy(fontWeight = FontWeight.SemiBold),
                            color = palette.dangerAccent,
                        )
                        Text(
                            text = stringResource(
                                if (isDelete) R.string.spacepro_agent_delete_confirm_body
                                else R.string.spacepro_agent_close_confirm_body,
                            ),
                            style = spatialMetaStyle(),
                            color = PicoTheme.colorScheme.labelPrimary,
                        )
                        Row(
                            verticalAlignment = Alignment.CenterVertically,
                        ) {
                            val cancel: () -> Unit = { pendingDestructive = null }
                            Button(
                                onClick = cancel,
                                enabled = !busy,
                                size = ButtonDefaults.Regular,
                                modifier = Modifier.spatialCompactHitTarget(),
                                colors = ButtonDefaults.buttonColors(
                                    containerColor = palette.controlFill,
                                    contentColor = palette.primaryInk,
                                ),
                            ) {
                                Text(
                                    text = stringResource(R.string.spacepro_cancel),
                                    style = spatialMetaStyle(),
                                    maxLines = 1,
                                )
                            }
                            Spacer(Modifier.width(SpatialTokens.DestructiveGap))
                            val confirm: () -> Unit = {
                                confirmHaptic()
                                playSound(SpatialSoundCue.Close)
                                pendingDestructive = null
                                if (isDelete) actions.onDeleteSession(key) else actions.onCloseSession(key)
                            }
                            Button(
                                onClick = confirm,
                                enabled = !busy,
                                size = ButtonDefaults.Regular,
                                modifier = Modifier.spatialCompactHitTarget(),
                                colors = ButtonDefaults.buttonColors(
                                    containerColor = palette.dangerAccent,
                                    contentColor = Color.White,
                                ),
                            ) {
                                Text(
                                    text = stringResource(
                                        if (isDelete) R.string.spacepro_agent_delete_confirm_action
                                        else R.string.spacepro_agent_close_confirm_action,
                                    ),
                                    style = spatialMetaStyle(),
                                    maxLines = 1,
                                )
                            }
                        }
                    }
                }
            }

            if (!sessionError.isNullOrBlank()) {
                Row(
                    modifier = Modifier.fillMaxWidth(),
                    verticalAlignment = Alignment.CenterVertically,
                    horizontalArrangement = Arrangement.spacedBy(SpatialTokens.GapMin),
                ) {
                    Text(
                        text = localizedNotice(sessionError),
                        style = spatialMetaStyle(),
                        color = palette.dangerAccent,
                        modifier = Modifier.weight(1f),
                    )
                    if (sessionError == SpatialAgentLifecycleModel.UNCERTAIN_ERROR_CODE) {
                        val retry: () -> Unit = { actions.onRefreshSnapshot(key) }
                        Button(
                            onClick = retry,
                            size = ButtonDefaults.Regular,
                            modifier = Modifier.spatialCompactHitTarget(),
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
                    val dismiss: () -> Unit = { actions.onDismissError(key) }
                    Button(
                        onClick = dismiss,
                        size = ButtonDefaults.Regular,
                        modifier = Modifier.spatialCompactHitTarget(),
                        colors = ButtonDefaults.buttonColors(
                            containerColor = palette.controlFill,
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
        }
    }
}

/** Collapsible Archived Agents drawer header rendered inside `AgentsPane` when `agent_session_archives` is supported. */
@Composable
internal fun SpatialArchivedAgentsHeader(
    lifecycle: SpatialAgentLifecycleState,
    expanded: Boolean,
    onToggleExpanded: () -> Unit,
) {
    val palette = LocalSpatialPalette.current
    val stateLabel = stringResource(
        if (expanded) R.string.spacepro_state_expanded else R.string.spacepro_state_collapsed,
    )
    Row(
        modifier = Modifier
            .fillMaxWidth()
            .defaultMinSize(minHeight = SpatialTokens.CompactHitMin)
            .clip(RoundedCornerShape(SpatialTokens.ControlRadius))
            .background(palette.readingInset)
            .spatialControlFocus()
            .then(if (palette.isDark) Modifier else Modifier.spatialHoverEffect())
            .semantics { stateDescription = stateLabel }
            .clickable(role = Role.Button, onClick = onToggleExpanded)
            .padding(horizontal = 14.dp, vertical = 10.dp),
        verticalAlignment = Alignment.CenterVertically,
        horizontalArrangement = Arrangement.spacedBy(10.dp),
    ) {
        Text(
            text = if (expanded) "▾" else "▸",
            style = spatialMetaStyle(),
            color = palette.secondaryInk,
            maxLines = 1,
        )
        Text(
            text = stringResource(R.string.spacepro_agent_archived_header),
            style = spatialBodyStyle().copy(fontWeight = FontWeight.SemiBold),
            color = PicoTheme.colorScheme.labelPrimary,
            modifier = Modifier.weight(1f),
            maxLines = 1,
        )
        if (lifecycle.archivedSessions.isNotEmpty()) {
            Text(
                text = "${lifecycle.archivedSessions.size}",
                style = spatialMetaStyle(),
                color = PicoTheme.colorScheme.labelTertiary,
                maxLines = 1,
            )
        }
    }
}

/** Calm archived Agent session row with a single-pinch Restore control. */
@Composable
internal fun SpatialArchivedAgentRow(
    session: Session,
    machine: Machine?,
    busy: Boolean,
    onRestore: () -> Unit,
) {
    val palette = LocalSpatialPalette.current
    val confirmHaptic = rememberSpatialConfirmHaptic()
    val playSound = rememberSpatialAudioFeedback()
    Row(
        modifier = Modifier
            .fillMaxWidth()
            .clip(RoundedCornerShape(SpatialTokens.CardRadius))
            .background(palette.cardSurface)
            .border(1.dp, palette.subtleBorder, RoundedCornerShape(SpatialTokens.CardRadius))
            .padding(horizontal = 16.dp, vertical = 12.dp),
        verticalAlignment = Alignment.CenterVertically,
        horizontalArrangement = Arrangement.spacedBy(SpatialTokens.GapMin),
    ) {
        Column(modifier = Modifier.weight(1f), verticalArrangement = Arrangement.spacedBy(4.dp)) {
            Text(
                text = session.displayTitle,
                style = spatialBodyStyle().copy(fontWeight = FontWeight.SemiBold),
                color = PicoTheme.colorScheme.labelPrimary,
                maxLines = 1,
                overflow = TextOverflow.Ellipsis,
            )
            val context = listOfNotNull(
                session.agentLabel.takeIf(String::isNotBlank),
                machine?.displayName,
                session.folderName.takeIf(String::isNotBlank),
                session.branch?.takeIf(String::isNotBlank),
            ).distinct().joinToString(" · ")
            if (context.isNotBlank()) {
                Text(
                    text = context,
                    style = spatialMetaStyle(),
                    color = PicoTheme.colorScheme.labelSecondary,
                    maxLines = 1,
                    overflow = TextOverflow.Ellipsis,
                )
            }
        }
        val restore: () -> Unit = {
            confirmHaptic()
            playSound(SpatialSoundCue.On)
            onRestore()
        }
        Button(
            onClick = restore,
            enabled = !busy,
            size = ButtonDefaults.Regular,
            modifier = Modifier.spatialCompactHitTarget(),
            colors = ButtonDefaults.buttonColors(
                containerColor = palette.controlFill,
                contentColor = palette.primaryInk,
            ),
        ) {
            Text(
                text = stringResource(R.string.spacepro_agent_restore),
                style = spatialMetaStyle(),
                maxLines = 1,
            )
        }
    }
}

/** Calm archived Agents load-error notice with Retry control. */
@Composable
internal fun SpatialArchivedAgentsErrorRow(
    error: String,
    onRetry: () -> Unit,
) {
    val palette = LocalSpatialPalette.current
    Row(
        modifier = Modifier.fillMaxWidth().padding(horizontal = 4.dp),
        verticalAlignment = Alignment.CenterVertically,
        horizontalArrangement = Arrangement.spacedBy(SpatialTokens.GapMin),
    ) {
        Text(
            text = localizedNotice(error),
            style = spatialMetaStyle(),
            color = palette.dangerAccent,
            modifier = Modifier.weight(1f),
        )
        val retry: () -> Unit = onRetry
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
