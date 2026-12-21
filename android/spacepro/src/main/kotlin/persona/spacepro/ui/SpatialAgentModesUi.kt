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
import androidx.compose.foundation.layout.heightIn
import androidx.compose.foundation.layout.padding
import androidx.compose.foundation.layout.width
import androidx.compose.foundation.rememberScrollState
import androidx.compose.foundation.shape.RoundedCornerShape
import androidx.compose.foundation.verticalScroll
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
import androidx.compose.ui.res.stringResource
import androidx.compose.ui.semantics.Role
import androidx.compose.ui.semantics.semantics
import androidx.compose.ui.semantics.stateDescription
import androidx.compose.ui.text.font.FontWeight
import androidx.compose.ui.text.style.TextOverflow
import androidx.compose.ui.unit.dp
import com.pico.spatial.ui.design.Button
import com.pico.spatial.ui.design.ButtonDefaults
import com.pico.spatial.ui.design.PicoTheme
import com.pico.spatial.ui.design.Text
import com.pico.spatial.ui.foundation.hover.spatialHoverEffect
import persona.core.contracts.Session
import persona.core.contracts.SessionKey
import persona.core.contracts.api.ChatActionResult
import persona.core.domain.models.AgentModelPanel
import persona.core.domain.models.ModelPanel
import persona.core.domain.models.SessionSpeed
import persona.core.domain.sort.canAttach
import persona.core.domain.sort.listedModes
import persona.core.domain.sort.stoppedClaudeModes
import persona.spacepro.R
import persona.spacepro.state.SpatialAgentModesModel
import persona.spacepro.state.SpatialUiState

/** Action callbacks for Wave 15 native Agent session mode controls (strictly Agents surfaces). */
class AgentModeActions(
    val onPrepare: (SessionKey, Boolean) -> Unit = { _, _ -> },
    val onSetPermissionMode: (SessionKey, String) -> Unit = { _, _ -> },
    val onSetModelAndEffort: (SessionKey, String, String?) -> Unit = { _, _, _ -> },
    val onSetEffortOnly: (SessionKey, String) -> Unit = { _, _ -> },
    val onSetSpeedTier: (SessionKey, String) -> Unit = { _, _ -> },
    val onSetUltracode: (SessionKey, Boolean) -> Unit = { _, _ -> },
    val onDismissUltracodeLost: (SessionKey) -> Unit = {},
    val onAttachSession: (SessionKey) -> Unit = {},
    val onVerifyUncertain: (SessionKey) -> Unit = {},
    val onDismissError: (SessionKey) -> Unit = {},
)

/** Compact header toggle pill opening the native Agent mode control tray (strictly Agents-only, Super Rule 4). */
@Composable
internal fun SpatialAgentModesHeaderAction(
    session: Session?,
    state: SpatialUiState,
    expanded: Boolean,
    onToggleExpanded: () -> Unit,
) {
    if (!SpatialAgentModesModel.isModePanelAvailable(session, state.hubFeatures)) return
    val current = session ?: return
    val palette = LocalSpatialPalette.current
    val expandedLabel = stringResource(R.string.spacepro_state_expanded)
    val collapsedLabel = stringResource(R.string.spacepro_state_collapsed)
    val summary = remember(current, state.agentModes) {
        SpatialAgentModesModel.summaryBadge(current, state.agentModes)
    }
    val label = summary.ifBlank { stringResource(R.string.spacepro_agent_modes_title) }
    val toggleExpanded: () -> Unit = onToggleExpanded
    Button(
        onClick = toggleExpanded,
        size = ButtonDefaults.Regular,
        modifier = Modifier
            .spatialCompactHitTarget()
            .semantics { stateDescription = if (expanded) expandedLabel else collapsedLabel },
        colors = ButtonDefaults.buttonColors(
            containerColor = if (expanded) palette.accentFill else palette.controlFill,
            contentColor = if (expanded) Color.White else palette.primaryInk,
        ),
    ) {
        Text(
            text = label,
            style = spatialMetaStyle(),
            maxLines = 1,
            overflow = TextOverflow.Ellipsis,
        )
    }
}

/**
 * Bounded, scrollable single-layer Cloud Crystal native Agent runtime mode control tray for Agent Inspector
 * and Detached Agent windows:
 * - Error & uncertain-write verification banner pinned at the TOP (always reachable, never pushed off-screen)
 * - Permission mode switching with explicit >= 24 dp vertical dead-zone and 2-step confirmation before
 *   elevated modes (`bypassPermissions` or runtime `auto` that may degrade to bypass)
 * - Distinct queued-bypass (`bypassPending`) indicator with 1-pinch cancel
 * - Model & Effort selection backed by Persona Core [AgentModelPanel] with "Show all" expansion
 * - Standalone Speed tier (`SessionSpeed`) & Claude Ultracode toggle (including queued-toggle cancellation)
 * - Codex `Attach` live button when `session.canAttach` is advertised
 */
@OptIn(ExperimentalLayoutApi::class)
@Composable
internal fun SpatialAgentModesTray(
    expanded: Boolean,
    state: SpatialUiState,
    session: Session?,
    actions: AgentModeActions,
    modifier: Modifier = Modifier,
) {
    val palette = LocalSpatialPalette.current
    val reduceMotion = LocalSpatialReduceMotion.current
    val confirmHaptic = rememberSpatialConfirmHaptic()
    val playSound = rememberSpatialAudioFeedback()
    val modesState = state.agentModes
    val sessionKey = session?.key
    val available = SpatialAgentModesModel.isModePanelAvailable(session, state.hubFeatures)

    var pendingElevatedMode by remember(sessionKey) { mutableStateOf<String?>(null) }
    var showAllModels by remember(sessionKey) { mutableStateOf(false) }
    val feedback = modesState.feedbackFor(sessionKey)
    val feedbackSeq = feedback?.seq ?: 0L
    var lastFeedbackSeq by remember(sessionKey) { mutableLongStateOf(feedbackSeq) }

    LaunchedEffect(expanded, sessionKey) {
        if (expanded && sessionKey != null && available) {
            actions.onPrepare(sessionKey, false)
        } else {
            pendingElevatedMode = null
        }
    }

    LaunchedEffect(sessionKey, feedbackSeq) {
        if (feedbackSeq > lastFeedbackSeq) {
            lastFeedbackSeq = feedbackSeq
            pendingElevatedMode = null
            playSound(SpatialSoundCue.Success)
        } else if (feedbackSeq < lastFeedbackSeq) {
            lastFeedbackSeq = feedbackSeq
            pendingElevatedMode = null
        }
    }

    AnimatedVisibility(
        visible = expanded && session != null && available,
        enter = SpatialMotion.revealEnter(reduceMotion),
        exit = SpatialMotion.revealExit(reduceMotion),
        modifier = modifier,
    ) {
        val current = session ?: return@AnimatedVisibility
        val key = current.key
        val busy = modesState.isBusy(key)
        val uncertainModes = modesState.isUncertain(SpatialAgentModesModel.OP_MODES, key)
        val uncertainAttach = modesState.isUncertain(SpatialAgentModesModel.OP_ATTACH, key)
        val errorRaw = modesState.errorFor(key)
        val partialApplied = modesState.hasPartialNotice(key)
        val isUncertainError = errorRaw == SpatialAgentModesModel.UNCERTAIN_ERROR_CODE || uncertainModes || uncertainAttach
        val errorText = when {
            errorRaw == SpatialAgentModesModel.UNCERTAIN_ERROR_CODE ->
                stringResource(R.string.spacepro_agent_modes_uncertain_notice)
            errorRaw == SpatialAgentModesModel.BUSY_ERROR_CODE ->
                stringResource(R.string.spacepro_agent_modes_busy_hint)
            !errorRaw.isNullOrBlank() -> localizedNotice(errorRaw)
            uncertainModes || uncertainAttach ->
                stringResource(R.string.spacepro_agent_modes_uncertain_notice)
            else -> null
        }

        val host = remember(current) { AgentModelPanel.modelHost(current) }
        val ownLauncher = remember(current) { AgentModelPanel.launcher(current) }
        val ownModelList = modesState.modelListFor(current.machineId, ownLauncher, host)
        val panel = remember(current, modesState, state.hubFeatures) {
            SpatialAgentModesModel.panelData(current, modesState, state.hubFeatures)
        }
        val ownProvider = remember(panel, ownLauncher) {
            panel.providers.firstOrNull { it.id == ownLauncher }
        }
        val permissionModes = remember(current) { SpatialAgentModesModel.permissionModeOptions(current) }
        val isListedModes = current.listedModes != null
        val activePermission = remember(current) { SpatialAgentModesModel.activePermissionMode(current) }
        val effortOptions = remember(current, ownModelList.list) {
            SpatialAgentModesModel.effortOptions(current, ownModelList.list)
        }
        val currentEffort = remember(current) { ModelPanel.normalizeEffort(current.effort) }
        val speedOptions = remember(current) { SpatialAgentModesModel.speedOptions(current) }
        val currentSpeed = remember(current) { SessionSpeed.current(current) ?: SessionSpeed.STANDARD }
        val canSwitchModel = remember(current) { AgentModelPanel.canSwitchModel(current) }
        val modelBusy = remember(current) { AgentModelPanel.busy(current) != null }
        val canUltracode = remember(current, state.hubFeatures) {
            SpatialAgentModesModel.canToggleUltracode(current, state.hubFeatures)
        }
        val selectedModelId = panel.state.current?.model

        Column(
            modifier = Modifier
                .fillMaxWidth()
                .padding(horizontal = SpatialTokens.GapMin)
                .clip(RoundedCornerShape(SpatialTokens.CardRadius))
                .background(palette.cardSurface)
                .border(1.dp, palette.subtleBorder, RoundedCornerShape(SpatialTokens.CardRadius))
                .heightIn(max = 360.dp)
                .padding(SpatialTokens.GapMin),
            verticalArrangement = Arrangement.spacedBy(SpatialTokens.GapMin),
        ) {
            // Pinned header + applied status / next-start hint (never scrolls out of viewport)
            Row(
                modifier = Modifier.fillMaxWidth(),
                horizontalArrangement = Arrangement.SpaceBetween,
                verticalAlignment = Alignment.CenterVertically,
            ) {
                Column(
                    modifier = Modifier.weight(1f),
                    verticalArrangement = Arrangement.spacedBy(4.dp),
                ) {
                    Text(
                        text = stringResource(R.string.spacepro_agent_modes_title),
                        style = spatialSubtitleStyle(),
                        color = PicoTheme.colorScheme.labelPrimary,
                        maxLines = 1,
                    )
                    if (current.stoppedClaudeModes) {
                        Text(
                            text = stringResource(R.string.spacepro_agent_modes_next_start_hint),
                            style = spatialMetaStyle(),
                            color = palette.cautionText,
                            maxLines = 2,
                        )
                    } else if (feedback != null && errorText == null) {
                        Text(
                            text = formatAppliedLabel(feedback.applied),
                            style = spatialMetaStyle(),
                            color = palette.positiveText,
                            maxLines = 1,
                        )
                    }
                }
                if (canSwitchModel) {
                    val retry: () -> Unit = { actions.onPrepare(key, true) }
                    Button(
                        onClick = retry,
                        enabled = !busy && !ownModelList.loading,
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
            }

            // Pinned error / uncertain verification / partial-completion banner (always visible outside scroll viewport, Astra R2 P2-#6, P2-#10)
            if (errorText != null || partialApplied) {
                val bannerContainer = if (errorText != null) palette.dangerContainer else palette.cautionContainer
                Column(
                    modifier = Modifier
                        .fillMaxWidth()
                        .clip(RoundedCornerShape(SpatialTokens.ControlRadius))
                        .background(bannerContainer)
                        .padding(horizontal = SpatialTokens.GapMin, vertical = SpatialTokens.GapCozy),
                    verticalArrangement = Arrangement.spacedBy(SpatialTokens.GapCozy),
                ) {
                    if (partialApplied && errorText != null) {
                        Text(
                            text = stringResource(R.string.spacepro_agent_modes_partial_failure),
                            style = spatialMetaStyle().copy(fontWeight = FontWeight.SemiBold),
                            color = palette.cautionText,
                            maxLines = 2,
                        )
                    }
                    Row(
                        modifier = Modifier.fillMaxWidth(),
                        horizontalArrangement = Arrangement.spacedBy(SpatialTokens.GapMin),
                        verticalAlignment = Alignment.CenterVertically,
                    ) {
                        Text(
                            text = errorText ?: stringResource(R.string.spacepro_agent_modes_partial_failure),
                            style = spatialMetaStyle(),
                            color = if (errorText != null) palette.dangerAccent else palette.cautionText,
                            modifier = Modifier.weight(1f),
                            maxLines = 3,
                        )
                        if (isUncertainError) {
                            val retry: () -> Unit = { actions.onVerifyUncertain(key) }
                            Button(
                                onClick = retry,
                                enabled = !busy,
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

            // Inner scrollable controls body so header & verification banner remain pinned at the top
            Column(
                modifier = Modifier
                    .fillMaxWidth()
                    .weight(1f, fill = false)
                    .verticalScroll(rememberScrollState()),
                verticalArrangement = Arrangement.spacedBy(SpatialTokens.GapMin),
            ) {

            // Codex live attach banner (only when session.canAttach)
            if (current.canAttach) {
                Row(
                    modifier = Modifier
                        .fillMaxWidth()
                        .clip(RoundedCornerShape(SpatialTokens.ControlRadius))
                        .background(palette.selectedSurface)
                        .border(1.dp, palette.subtleBorder, RoundedCornerShape(SpatialTokens.ControlRadius))
                        .padding(horizontal = SpatialTokens.GapMin, vertical = SpatialTokens.GapCozy),
                    horizontalArrangement = Arrangement.spacedBy(SpatialTokens.GapMin),
                    verticalAlignment = Alignment.CenterVertically,
                ) {
                    Text(
                        text = stringResource(R.string.spacepro_agent_modes_attach_hint),
                        style = spatialMetaStyle(),
                        color = PicoTheme.colorScheme.labelPrimary,
                        modifier = Modifier.weight(1f),
                        maxLines = 2,
                    )
                    val confirm: () -> Unit = {
                        confirmHaptic()
                        actions.onAttachSession(key)
                    }
                    Button(
                        onClick = confirm,
                        enabled = !busy && !uncertainAttach,
                        size = ButtonDefaults.Regular,
                        modifier = Modifier.spatialCompactHitTarget(),
                        colors = ButtonDefaults.buttonColors(
                            containerColor = palette.accentFill,
                            contentColor = Color.White,
                        ),
                    ) {
                        Text(
                            text = stringResource(R.string.spacepro_agent_modes_attach),
                            style = spatialMetaStyle(),
                            maxLines = 1,
                        )
                    }
                }
            }

            // Ultracode lost notice after resume (#582)
            if (current.ultracodeLostAt != null) {
                Row(
                    modifier = Modifier
                        .fillMaxWidth()
                        .clip(RoundedCornerShape(SpatialTokens.ControlRadius))
                        .background(palette.cautionContainer)
                        .padding(horizontal = SpatialTokens.GapMin, vertical = SpatialTokens.GapCozy),
                    horizontalArrangement = Arrangement.spacedBy(SpatialTokens.GapMin),
                    verticalAlignment = Alignment.CenterVertically,
                ) {
                    Text(
                        text = stringResource(R.string.spacepro_agent_modes_ultracode_lost),
                        style = spatialMetaStyle(),
                        color = palette.cautionText,
                        modifier = Modifier.weight(1f),
                        maxLines = 2,
                    )
                    if (canUltracode) {
                        val confirm: () -> Unit = {
                            confirmHaptic()
                            actions.onSetUltracode(key, true)
                        }
                        Button(
                            onClick = confirm,
                            enabled = !busy && !uncertainModes,
                            size = ButtonDefaults.Regular,
                            modifier = Modifier.spatialCompactHitTarget(),
                            colors = ButtonDefaults.buttonColors(
                                containerColor = palette.accentFill,
                                contentColor = Color.White,
                            ),
                        ) {
                            Text(
                                text = stringResource(R.string.spacepro_agent_modes_ultracode_reenable),
                                style = spatialMetaStyle(),
                                maxLines = 1,
                            )
                        }
                    }
                    val dismiss: () -> Unit = { actions.onDismissUltracodeLost(key) }
                    Button(
                        onClick = dismiss,
                        enabled = !busy && !uncertainModes,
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

            // Permission Mode section: standard modes separated from elevated modes by explicit >= 24 dp vertical dead-zone (Astra P2-#15)
            if (permissionModes.isNotEmpty()) {
                val standardModes = remember(current, permissionModes) {
                    permissionModes.filterNot { SpatialAgentModesModel.requiresElevatedConfirmation(current, it) }
                }
                val elevatedModes = remember(current, permissionModes) {
                    permissionModes.filter { SpatialAgentModesModel.requiresElevatedConfirmation(current, it) }
                }
                Column(verticalArrangement = Arrangement.spacedBy(SpatialTokens.GapCozy)) {
                    Text(
                        text = stringResource(R.string.spacepro_agent_modes_permission_label),
                        style = spatialMetaStyle().copy(fontWeight = FontWeight.SemiBold),
                        color = PicoTheme.colorScheme.labelSecondary,
                        maxLines = 1,
                    )
                    if (standardModes.isNotEmpty()) {
                        FlowRow(
                            horizontalArrangement = Arrangement.spacedBy(SpatialTokens.GapMin),
                            verticalArrangement = Arrangement.spacedBy(SpatialTokens.GapMin),
                        ) {
                            standardModes.forEach { mode ->
                                // Active running mode stays selected even while a bypass restart is pending (Astra P2-#8).
                                val selected = activePermission == mode
                                SpatialModeOptionPill(
                                    label = permissionModeLabel(mode, isListedModes),
                                    selected = selected,
                                    enabled = !busy && !uncertainModes,
                                    elevated = false,
                                    onClick = {
                                        pendingElevatedMode = null
                                        confirmHaptic()
                                        actions.onSetPermissionMode(key, mode)
                                    },
                                )
                            }
                        }
                    }
                    if (elevatedModes.isNotEmpty()) {
                        if (standardModes.isNotEmpty()) {
                            // Unclickable >= 24 dp vertical dead-zone survives every window width & FlowRow wrap!
                            Spacer(Modifier.height(SpatialTokens.DestructiveGap - SpatialTokens.GapCozy))
                        }
                        FlowRow(
                            horizontalArrangement = Arrangement.spacedBy(SpatialTokens.GapMin),
                            verticalArrangement = Arrangement.spacedBy(SpatialTokens.GapMin),
                        ) {
                            elevatedModes.forEach { mode ->
                                val selected = activePermission == mode
                                SpatialModeOptionPill(
                                    label = permissionModeLabel(mode, isListedModes),
                                    selected = selected,
                                    enabled = !busy && !uncertainModes,
                                    elevated = true,
                                    onClick = {
                                        if (!selected) {
                                            pendingElevatedMode = if (pendingElevatedMode == mode) null else mode
                                        }
                                    },
                                )
                            }
                        }
                    }
                    if (current.bypassPending) {
                        Row(
                            modifier = Modifier
                                .fillMaxWidth()
                                .clip(RoundedCornerShape(SpatialTokens.ControlRadius))
                                .background(palette.cautionContainer)
                                .padding(horizontal = SpatialTokens.GapMin, vertical = SpatialTokens.GapCozy),
                            horizontalArrangement = Arrangement.spacedBy(SpatialTokens.GapMin),
                            verticalAlignment = Alignment.CenterVertically,
                        ) {
                            Text(
                                text = stringResource(R.string.spacepro_agent_modes_bypass_pending_banner),
                                style = spatialMetaStyle(),
                                color = palette.cautionText,
                                modifier = Modifier.weight(1f),
                                maxLines = 2,
                            )
                            val cancel: () -> Unit = {
                                confirmHaptic()
                                actions.onSetPermissionMode(key, activePermission)
                            }
                            Button(
                                onClick = cancel,
                                enabled = !busy && !uncertainModes,
                                size = ButtonDefaults.Regular,
                                modifier = Modifier.spatialCompactHitTarget(),
                                colors = ButtonDefaults.buttonColors(
                                    containerColor = palette.controlFill,
                                    contentColor = palette.primaryInk,
                                ),
                            ) {
                                Text(
                                    text = stringResource(R.string.spacepro_agent_modes_bypass_cancel),
                                    style = spatialMetaStyle(),
                                    maxLines = 1,
                                )
                            }
                        }
                    }
                    if (current.autoDegraded) {
                        Text(
                            text = stringResource(R.string.spacepro_agent_modes_auto_degraded),
                            style = spatialMetaStyle(),
                            color = palette.cautionText,
                            maxLines = 2,
                        )
                    }
                    pendingElevatedMode?.let { targetMode ->
                        val promptRes = if (targetMode == "auto") {
                            R.string.spacepro_agent_modes_auto_confirm_prompt
                        } else {
                            R.string.spacepro_agent_modes_bypass_confirm_prompt
                        }
                        val actionRes = if (targetMode == "auto") {
                            R.string.spacepro_agent_modes_auto_confirm_action
                        } else {
                            R.string.spacepro_agent_modes_bypass_confirm_action
                        }
                        Row(
                            modifier = Modifier
                                .fillMaxWidth()
                                .clip(RoundedCornerShape(SpatialTokens.ControlRadius))
                                .background(palette.dangerContainer)
                                .padding(horizontal = SpatialTokens.GapMin, vertical = SpatialTokens.GapCozy),
                            horizontalArrangement = Arrangement.spacedBy(SpatialTokens.GapMin),
                            verticalAlignment = Alignment.CenterVertically,
                        ) {
                            Text(
                                text = stringResource(promptRes),
                                style = spatialMetaStyle(),
                                color = palette.dangerAccent,
                                modifier = Modifier.weight(1f),
                                maxLines = 3,
                            )
                            val cancel: () -> Unit = { pendingElevatedMode = null }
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
                                Text(stringResource(R.string.spacepro_cancel), style = spatialMetaStyle(), maxLines = 1)
                            }
                            Spacer(Modifier.width(SpatialTokens.DestructiveGap - SpatialTokens.GapMin))
                            val confirm: () -> Unit = {
                                confirmHaptic()
                                pendingElevatedMode = null
                                actions.onSetPermissionMode(key, targetMode)
                            }
                            Button(
                                onClick = confirm,
                                enabled = !busy && !uncertainModes,
                                size = ButtonDefaults.Regular,
                                modifier = Modifier.spatialCompactHitTarget(),
                                colors = ButtonDefaults.buttonColors(
                                    containerColor = palette.dangerAccent,
                                    contentColor = palette.onDangerAccent,
                                ),
                            ) {
                                Text(
                                    text = stringResource(actionRes),
                                    style = spatialMetaStyle(),
                                    maxLines = 1,
                                )
                            }
                        }
                    }
                }
            }

            // Model selection section (with expandable "Show all" when > 8 models, Astra P2-#16)
            if (canSwitchModel) {
                val models = ownProvider?.models.orEmpty()
                val visibleModels = remember(models, showAllModels) {
                    if (showAllModels || models.size <= 8) models else models.take(8)
                }
                Column(verticalArrangement = Arrangement.spacedBy(SpatialTokens.GapCozy)) {
                    Row(
                        modifier = Modifier.fillMaxWidth(),
                        horizontalArrangement = Arrangement.SpaceBetween,
                        verticalAlignment = Alignment.CenterVertically,
                    ) {
                        Text(
                            text = stringResource(R.string.spacepro_agent_modes_model_label),
                            style = spatialMetaStyle().copy(fontWeight = FontWeight.SemiBold),
                            color = PicoTheme.colorScheme.labelSecondary,
                            maxLines = 1,
                        )
                        if (modelBusy) {
                            Text(
                                text = stringResource(R.string.spacepro_agent_modes_busy_hint),
                                style = spatialMetaStyle(),
                                color = palette.cautionText,
                                maxLines = 1,
                            )
                        }
                    }
                    when {
                        ownModelList.loading && models.isEmpty() -> {
                            Text(
                                text = stringResource(R.string.spacepro_agent_modes_loading_models),
                                style = spatialMetaStyle(),
                                color = PicoTheme.colorScheme.labelTertiary,
                                maxLines = 1,
                            )
                        }
                        models.isEmpty() && !ownModelList.error.isNullOrBlank() -> {
                            Text(
                                text = localizedNotice(ownModelList.error ?: ""),
                                style = spatialMetaStyle(),
                                color = palette.dangerAccent,
                                maxLines = 2,
                            )
                        }
                        models.isNotEmpty() -> {
                            FlowRow(
                                horizontalArrangement = Arrangement.spacedBy(SpatialTokens.GapMin),
                                verticalArrangement = Arrangement.spacedBy(SpatialTokens.GapMin),
                            ) {
                                visibleModels.forEach { model ->
                                    val selected = selectedModelId != null && selectedModelId.equals(model.id, ignoreCase = true)
                                    // Never forward a stale effort onto effort-encoded variants (e.g., AGY `-low`) whose `efforts` is empty (Astra P2-#13).
                                    val targetEffort = if (model.efforts.isEmpty()) {
                                        null
                                    } else {
                                        currentEffort?.takeIf { it in model.efforts }
                                    }
                                    SpatialModeOptionPill(
                                        label = model.name.ifBlank { model.id },
                                        selected = selected,
                                        enabled = !busy && !uncertainModes && !modelBusy && ownProvider?.locked != true,
                                        elevated = false,
                                        onClick = {
                                            confirmHaptic()
                                            actions.onSetModelAndEffort(key, model.id, targetEffort)
                                        },
                                    )
                                }
                                if (models.size > 8) {
                                    val toggleExpanded: () -> Unit = { showAllModels = !showAllModels }
                                    Button(
                                        onClick = toggleExpanded,
                                        size = ButtonDefaults.Regular,
                                        modifier = Modifier.spatialCompactHitTarget(),
                                        colors = ButtonDefaults.buttonColors(
                                            containerColor = palette.controlFill,
                                            contentColor = palette.primaryInk,
                                        ),
                                    ) {
                                        Text(
                                            text = if (showAllModels) {
                                                stringResource(R.string.spacepro_agent_modes_show_fewer_models)
                                            } else {
                                                stringResource(R.string.spacepro_agent_modes_show_all_models, models.size)
                                            },
                                            style = spatialMetaStyle(),
                                            maxLines = 1,
                                        )
                                    }
                                }
                            }
                        }
                    }
                }
            }

            // Effort level section
            if (effortOptions.isNotEmpty()) {
                Column(verticalArrangement = Arrangement.spacedBy(SpatialTokens.GapCozy)) {
                    Text(
                        text = stringResource(R.string.spacepro_agent_modes_effort_label),
                        style = spatialMetaStyle().copy(fontWeight = FontWeight.SemiBold),
                        color = PicoTheme.colorScheme.labelSecondary,
                        maxLines = 1,
                    )
                    FlowRow(
                        horizontalArrangement = Arrangement.spacedBy(SpatialTokens.GapMin),
                        verticalArrangement = Arrangement.spacedBy(SpatialTokens.GapMin),
                    ) {
                        effortOptions.forEach { level ->
                            val selected = currentEffort == level
                            SpatialModeOptionPill(
                                label = effortLabel(level),
                                selected = selected,
                                enabled = !busy && !uncertainModes,
                                elevated = false,
                                onClick = {
                                    confirmHaptic()
                                    actions.onSetEffortOnly(key, level)
                                },
                            )
                        }
                    }
                }
            }

            // Speed tier section (standalone POST .../modes {service_tier})
            if (speedOptions.isNotEmpty()) {
                Column(verticalArrangement = Arrangement.spacedBy(SpatialTokens.GapCozy)) {
                    Text(
                        text = stringResource(R.string.spacepro_agent_modes_speed_label),
                        style = spatialMetaStyle().copy(fontWeight = FontWeight.SemiBold),
                        color = PicoTheme.colorScheme.labelSecondary,
                        maxLines = 1,
                    )
                    FlowRow(
                        horizontalArrangement = Arrangement.spacedBy(SpatialTokens.GapMin),
                        verticalArrangement = Arrangement.spacedBy(SpatialTokens.GapMin),
                    ) {
                        speedOptions.forEach { option ->
                            val selected = currentSpeed == option.id
                            SpatialModeOptionPill(
                                label = speedLabel(option.id, option.name),
                                selected = selected,
                                enabled = !busy && !uncertainModes,
                                elevated = false,
                                onClick = {
                                    confirmHaptic()
                                    actions.onSetSpeedTier(key, option.id)
                                },
                            )
                        }
                    }
                }
            }

            // Claude Code Ultracode standalone toggle (with queued-toggle cancellation support, Astra P2-#7)
            if (canUltracode) {
                val effectiveOn = SpatialAgentModesModel.effectiveUltracodeTarget(current)
                val nextWireValue = SpatialAgentModesModel.nextUltracodeWireValue(current)
                val toggleLabelRes = when {
                    current.ultracodePending && effectiveOn -> R.string.spacepro_agent_modes_ultracode_pending_on
                    current.ultracodePending && !effectiveOn -> R.string.spacepro_agent_modes_ultracode_pending_off
                    effectiveOn -> R.string.spacepro_agent_modes_ultracode_on
                    else -> R.string.spacepro_agent_modes_ultracode_off
                }
                Row(
                    modifier = Modifier.fillMaxWidth(),
                    horizontalArrangement = Arrangement.SpaceBetween,
                    verticalAlignment = Alignment.CenterVertically,
                ) {
                    Column(
                        modifier = Modifier.weight(1f),
                        verticalArrangement = Arrangement.spacedBy(2.dp),
                    ) {
                        Text(
                            text = stringResource(R.string.spacepro_agent_modes_ultracode_label),
                            style = spatialMetaStyle().copy(fontWeight = FontWeight.SemiBold),
                            color = PicoTheme.colorScheme.labelSecondary,
                            maxLines = 1,
                        )
                        val note = current.ultracodeNote?.takeIf(String::isNotBlank)
                            ?: if (current.ultracodePending) stringResource(R.string.spacepro_agent_modes_ultracode_pending) else null
                        if (note != null) {
                            Text(
                                text = note,
                                style = spatialMetaStyle(),
                                color = PicoTheme.colorScheme.labelTertiary,
                                maxLines = 2,
                            )
                        }
                    }
                    SpatialModeOptionPill(
                        label = stringResource(toggleLabelRes),
                        selected = effectiveOn,
                        enabled = !busy && !uncertainModes,
                        elevated = false,
                        onClick = {
                            confirmHaptic()
                            actions.onSetUltracode(key, nextWireValue)
                        },
                    )
                }
            }
            }
        }
    }
}

@Composable
private fun SpatialModeOptionPill(
    label: String,
    selected: Boolean,
    enabled: Boolean,
    elevated: Boolean,
    onClick: () -> Unit,
) {
    val palette = LocalSpatialPalette.current
    val shape = RoundedCornerShape(SpatialTokens.PillRadius)
    val bg = when {
        selected && elevated -> palette.dangerAccent
        selected -> palette.accentFill
        elevated -> palette.dangerContainer
        else -> palette.controlFill
    }
    val fg = when {
        selected && elevated -> palette.onDangerAccent
        selected -> palette.onAccent
        elevated -> palette.dangerAccent
        else -> palette.primaryInk
    }
    val borderColor = when {
        selected && !elevated && palette.isDark -> palette.strongAccentInk
        selected -> Color.Transparent
        elevated -> palette.dangerAccent.copy(alpha = 0.45f)
        else -> palette.subtleBorder
    }
    val selectedState = stringResource(R.string.spacepro_state_selected)
    val confirm: () -> Unit = onClick
    Box(
        modifier = Modifier
            .defaultMinSize(minWidth = SpatialTokens.CompactHitMin, minHeight = SpatialTokens.CompactHitMin)
            .clip(shape)
            .background(if (enabled) bg else bg.copy(alpha = 0.55f))
            .border(1.dp, borderColor, shape)
            .then(if (palette.isDark) Modifier else Modifier.spatialHoverEffect())
            .clickable(enabled = enabled, role = Role.Button, onClick = confirm)
            .semantics {
                if (selected) stateDescription = selectedState
            }
            .padding(horizontal = 16.dp, vertical = 10.dp),
        contentAlignment = Alignment.Center,
    ) {
        Text(
            text = label,
            style = spatialMetaStyle().copy(fontWeight = if (selected) FontWeight.SemiBold else FontWeight.Medium),
            color = if (enabled) fg else fg.copy(alpha = 0.55f),
            maxLines = 1,
            overflow = TextOverflow.Ellipsis,
        )
    }
}

@Composable
private fun permissionModeLabel(mode: String, isListedModes: Boolean): String = when (mode) {
    "default" -> stringResource(
        if (isListedModes) R.string.spacepro_agent_mode_perm_launcher_default
        else R.string.spacepro_agent_mode_perm_default,
    )
    "acceptEdits" -> stringResource(R.string.spacepro_agent_mode_perm_accept_edits)
    "plan" -> stringResource(R.string.spacepro_agent_mode_perm_plan)
    "auto" -> stringResource(R.string.spacepro_agent_mode_perm_auto)
    "bypassPermissions" -> stringResource(R.string.spacepro_agent_mode_perm_bypass)
    else -> mode
}

@Composable
private fun effortLabel(level: String): String = when (level.lowercase()) {
    "low" -> stringResource(R.string.spacepro_agent_mode_effort_low)
    "medium" -> stringResource(R.string.spacepro_agent_mode_effort_medium)
    "high" -> stringResource(R.string.spacepro_agent_mode_effort_high)
    "xhigh" -> stringResource(R.string.spacepro_agent_mode_effort_xhigh)
    "max" -> stringResource(R.string.spacepro_agent_mode_effort_max)
    else -> level
}

@Composable
private fun speedLabel(id: String, serverName: String): String = when (id) {
    SessionSpeed.STANDARD -> stringResource(R.string.spacepro_agent_mode_speed_standard)
    SessionSpeed.FAST -> stringResource(R.string.spacepro_agent_mode_speed_fast)
    SessionSpeed.ULTRAFAST -> stringResource(R.string.spacepro_agent_mode_speed_ultrafast)
    else -> serverName.ifBlank { id }
}

@Composable
private fun formatAppliedLabel(applied: String): String = when (applied) {
    ChatActionResult.APPLIED_NOW -> stringResource(R.string.spacepro_agent_modes_applied_now)
    ChatActionResult.APPLIED_RESTART -> stringResource(R.string.spacepro_agent_modes_applied_restart)
    ChatActionResult.APPLIED_RESUME -> stringResource(R.string.spacepro_agent_modes_applied_resume)
    SpatialAgentModesModel.APPLIED_QUEUED -> stringResource(R.string.spacepro_agent_modes_ultracode_pending)
    SpatialAgentModesModel.APPLIED_ATTACHED -> stringResource(R.string.spacepro_agent_modes_applied_attached)
    SpatialAgentModesModel.APPLIED_DISMISSED -> stringResource(R.string.spacepro_agent_modes_applied_dismissed)
    else -> stringResource(R.string.spacepro_agent_modes_applied_now)
}
