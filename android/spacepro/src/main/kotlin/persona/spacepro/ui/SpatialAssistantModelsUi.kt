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
import androidx.compose.runtime.Composable
import androidx.compose.runtime.LaunchedEffect
import androidx.compose.runtime.getValue
import androidx.compose.runtime.mutableStateOf
import androidx.compose.runtime.remember
import androidx.compose.runtime.setValue
import androidx.compose.ui.Alignment
import androidx.compose.ui.Modifier
import androidx.compose.ui.draw.alpha
import androidx.compose.ui.draw.clip
import androidx.compose.ui.graphics.Color
import androidx.compose.ui.res.stringResource
import androidx.compose.ui.semantics.Role
import androidx.compose.ui.semantics.selected
import androidx.compose.ui.semantics.semantics
import androidx.compose.ui.text.font.FontWeight
import androidx.compose.ui.text.style.TextOverflow
import androidx.compose.ui.unit.dp
import com.pico.spatial.ui.design.PicoTheme
import com.pico.spatial.ui.design.Text
import com.pico.spatial.ui.design.TextField
import persona.core.contracts.api.AgentLauncher
import persona.core.contracts.api.AssistantReadiness
import persona.core.contracts.api.MODEL_ROLE_LIMIT
import persona.core.contracts.api.ModelRole
import persona.core.contracts.api.ReadinessStep
import persona.core.contracts.api.SUPERVISE_ROLE
import persona.core.domain.models.PersonaModelPanel
import persona.spacepro.R
import persona.spacepro.state.SpatialAssistantModelsErrorKind
import persona.spacepro.state.SpatialAssistantModelsModel
import persona.spacepro.state.SpatialAssistantModelsNoticeKind
import persona.spacepro.state.SpatialAssistantModelsState
import persona.spacepro.state.SpatialAssistantModelsTab
import persona.spacepro.state.SpatialModelRoleDraft
import persona.spacepro.state.SpatialPendingSwitch
import persona.spacepro.state.SpatialUiState
import persona.spacepro.state.WorkspaceMode

/** Generation-fenced callbacks for Wave 43 Assistant Model Picker, Collaboration Model Roles & Readiness Probe. */
class AssistantModelsActions(
    val onRefresh: (expectedHubGen: Long, refreshLaunchers: Boolean) -> Unit,
    val onSelectLauncher: (launcherName: String, refresh: Boolean, expectedHubGen: Long) -> Unit,
    val onApplyModelPick: (launcher: String, model: String?, effort: String?, expectedHubGen: Long) -> Unit,
    val onConfirmPendingSwitch: (expectedHubGen: Long) -> Unit,
    val onCancelPendingSwitch: (expectedHubGen: Long) -> Unit,
    val onToggleModelPickPinned: (pinned: Boolean, expectedHubGen: Long) -> Unit,
    val onClearModelPick: (expectedHubGen: Long) -> Unit,
    val onRestoreLastGood: (expectedHubGen: Long) -> Unit,
    val onSaveModelRole: (existingId: String?, draft: SpatialModelRoleDraft, expectedHubGen: Long) -> Unit,
    val onDeleteModelRole: (roleId: String, expectedHubGen: Long) -> Unit,
    val onProbeReadiness: (expectedHubGen: Long) -> Unit,
    val onSetReadinessDismissed: (dismissed: Boolean, expectedHubGen: Long) -> Unit,
    val onDismissFeedback: (expectedHubGen: Long) -> Unit,
)

private enum class ModelsPillTone {
    Primary,
    Neutral,
    DangerSubtle,
    DangerSolid,
}

@Composable
private fun ModelsActionPill(
    label: String,
    onClick: () -> Unit,
    modifier: Modifier = Modifier,
    enabled: Boolean = true,
    tone: ModelsPillTone = ModelsPillTone.Neutral,
    isSelected: Boolean = false,
    compact: Boolean = false,
) {
    val palette = LocalSpatialPalette.current
    val shape = RoundedCornerShape(SpatialTokens.ControlRadius)
    val bgColor = when (tone) {
        ModelsPillTone.Primary -> palette.accentFill
        ModelsPillTone.Neutral -> if (isSelected) palette.selectedSurface else palette.controlFill
        ModelsPillTone.DangerSubtle -> palette.dangerContainer
        ModelsPillTone.DangerSolid -> palette.dangerAccent
    }
    val fgColor = when (tone) {
        ModelsPillTone.Primary -> palette.onAccent
        ModelsPillTone.Neutral -> if (isSelected) palette.strongAccentInk else palette.primaryInk
        ModelsPillTone.DangerSubtle -> if (palette.isDark) Color(0xFFFFB4AE) else palette.dangerAccent
        ModelsPillTone.DangerSolid -> Color.White
    }
    val borderColor = when (tone) {
        ModelsPillTone.Primary -> palette.accentFill.copy(alpha = 0.85f)
        ModelsPillTone.Neutral -> if (isSelected) palette.accent else palette.subtleBorder
        ModelsPillTone.DangerSubtle -> palette.dangerAccent.copy(alpha = 0.42f)
        ModelsPillTone.DangerSolid -> palette.dangerAccent
    }
    Box(
        modifier = modifier
            .defaultMinSize(minWidth = 44.dp, minHeight = if (compact) 40.dp else 44.dp)
            .clip(shape)
            .alpha(if (enabled) 1f else 0.45f)
            .background(bgColor)
            .border(1.dp, borderColor, shape)
            .spatialAdaptiveHover(SpatialTokens.ControlRadius)
            .semantics { selected = isSelected }
            .clickable(enabled = enabled, role = Role.Button, onClick = onClick)
            .padding(horizontal = if (compact) 12.dp else 14.dp, vertical = if (compact) 8.dp else 10.dp),
        contentAlignment = Alignment.Center,
    ) {
        Text(
            text = label,
            style = if (compact) {
                spatialMetaStyle().copy(fontWeight = FontWeight.SemiBold)
            } else {
                spatialBodyStyle().copy(fontWeight = FontWeight.SemiBold)
            },
            color = fgColor,
            maxLines = 1,
            overflow = TextOverflow.Ellipsis,
        )
    }
}

@Composable
private fun ModelsBadgePill(
    text: String,
    containerColor: Color,
    contentColor: Color,
) {
    Box(
        modifier = Modifier
            .clip(RoundedCornerShape(SpatialTokens.PillRadius))
            .background(containerColor)
            .padding(horizontal = 8.dp, vertical = 3.dp),
        contentAlignment = Alignment.Center,
    ) {
        Text(
            text = text,
            style = spatialMetaStyle().copy(fontWeight = FontWeight.SemiBold),
            color = contentColor,
            maxLines = 1,
            overflow = TextOverflow.Ellipsis,
        )
    }
}

@Composable
fun SpatialAssistantModelsSection(
    state: SpatialUiState,
    actions: AssistantModelsActions,
    modifier: Modifier = Modifier,
) {
    val hubGen = state.machineTelemetry.hubGeneration
    val modelsState = state.assistantModels
    val isDemo = state.workspaceMode == WorkspaceMode.Demo
    val activeSession = state.activeAssistantSession
    val activeManager = SpatialAssistantModelsModel.normalizeManager(activeSession?.manager)
    val isMainSession = activeSession == null ||
        (!state.mainAssistantSessionId.isNullOrBlank() && activeSession.sessionId == state.mainAssistantSessionId)

    var expanded by remember(hubGen) { mutableStateOf(false) }
    var activeTab by remember(hubGen) { mutableStateOf(SpatialAssistantModelsTab.ModelPicker) }

    // Hoist all model-picker & role drafts above tab switching so navigating tabs never discards edits.
    var draftManager by remember(hubGen) { mutableStateOf(modelsState.loadedManager) }
    var draftModelId by remember(hubGen, activeSession?.key) {
        mutableStateOf(activeSession?.modelPick?.model.orEmpty())
    }
    var draftEffort by remember(hubGen, activeSession?.key) {
        mutableStateOf(activeSession?.modelPick?.effort.orEmpty())
    }
    var customModelInput by remember(hubGen, activeSession?.key) { mutableStateOf("") }
    var editingRoleId by remember(hubGen) { mutableStateOf<String?>(null) }
    var editRoleDraft by remember(hubGen) { mutableStateOf(SpatialModelRoleDraft()) }
    var createRoleExpanded by remember(hubGen) { mutableStateOf(false) }
    var createRoleDraft by remember(hubGen) { mutableStateOf(SpatialModelRoleDraft()) }
    var confirmingDeleteRoleId by remember(hubGen) { mutableStateOf<String?>(null) }

    val hasDirtyRoleDraft = editingRoleId != null || createRoleDraft != SpatialModelRoleDraft()
    val roleManagerMismatched = draftManager != modelsState.loadedManager

    LaunchedEffect(modelsState.loadedManager, hasDirtyRoleDraft) {
        if (modelsState.loadedManager != draftManager && !hasDirtyRoleDraft) {
            draftManager = modelsState.loadedManager
            confirmingDeleteRoleId = null
        }
    }

    LaunchedEffect(modelsState.selectedLauncherName, activeSession?.key) {
        val currentPick = activeSession?.modelPick
        if (currentPick != null && currentPick.launcher == modelsState.selectedLauncherName) {
            draftModelId = currentPick.model.orEmpty()
            draftEffort = currentPick.effort.orEmpty()
        } else {
            draftModelId = ""
            draftEffort = ""
        }
        customModelInput = ""
    }

    LaunchedEffect(modelsState.feedbackNonce, modelsState.feedbackKind) {
        when (modelsState.feedbackKind) {
            SpatialAssistantModelsNoticeKind.RoleSaved -> {
                editingRoleId = null
                createRoleDraft = SpatialModelRoleDraft()
                createRoleExpanded = false
            }
            SpatialAssistantModelsNoticeKind.RoleDeleted -> {
                confirmingDeleteRoleId = null
            }
            else -> Unit
        }
    }

    LaunchedEffect(modelsState.rolesView, roleManagerMismatched) {
        if (!roleManagerMismatched) {
            val ids = modelsState.rolesView?.roles?.keys.orEmpty()
            if (editingRoleId != null && editingRoleId !in ids) editingRoleId = null
            if (confirmingDeleteRoleId != null && confirmingDeleteRoleId !in ids) confirmingDeleteRoleId = null
        }
    }

    LaunchedEffect(expanded, hubGen, activeManager, activeSession?.key) {
        if (expanded && (
                !modelsState.loaded ||
                    modelsState.loadedManager != activeManager ||
                    modelsState.loadedSessionKey != activeSession?.key
                )
        ) {
            actions.onRefresh(hubGen, false)
        }
    }

    val currentSetup = remember(activeSession, isMainSession, state.hubFeatures, isDemo, modelsState.launcherList) {
        SpatialAssistantModelsModel.resolveCurrentSetup(
            session = activeSession,
            isMain = isMainSession,
            hubFeatures = state.hubFeatures,
            demoMode = isDemo,
            launcherList = modelsState.launcherList,
        )
    }

    val summary = when {
        modelsState.loading && !modelsState.loaded -> stringResource(R.string.spacepro_models_loading)
        !modelsState.loaded -> stringResource(R.string.spacepro_models_summary_tap)
        else -> {
            val providerLabel = modelsState.launcherList?.launchers
                ?.firstOrNull { it.name == currentSetup.provider }
                ?.title
                ?: currentSetup.provider.ifBlank { stringResource(R.string.spacepro_models_default_short) }
            val modelLabel = currentSetup.model?.takeIf(String::isNotBlank)
                ?: stringResource(R.string.spacepro_models_launcher_default)
            val roleCount = modelsState.rolesView?.roles?.size ?: 0
            stringResource(R.string.spacepro_models_summary_fmt, providerLabel, modelLabel, roleCount)
        }
    }

    CollapsibleSettingsBlock(
        title = stringResource(R.string.spacepro_models_section_title),
        summary = summary,
        expanded = expanded,
        onToggle = { expanded = !expanded },
    ) {
        Column(
            modifier = modifier.fillMaxWidth(),
            verticalArrangement = Arrangement.spacedBy(SpatialTokens.GapMin),
        ) {
            val controlsBusy = modelsState.busy || modelsState.loading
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
                    SpatialAssistantModelsTab.entries.forEach { tab ->
                        val selected = activeTab == tab
                        val label = when (tab) {
                            SpatialAssistantModelsTab.ModelPicker ->
                                stringResource(R.string.spacepro_models_tab_picker)
                            SpatialAssistantModelsTab.ModelRoles ->
                                stringResource(
                                    R.string.spacepro_models_tab_roles,
                                    modelsState.rolesView?.roles?.size ?: 0,
                                )
                            SpatialAssistantModelsTab.Readiness ->
                                stringResource(R.string.spacepro_models_tab_readiness)
                        }
                        ModelsActionPill(
                            label = label,
                            onClick = { activeTab = tab },
                            tone = if (selected) ModelsPillTone.Primary else ModelsPillTone.Neutral,
                            isSelected = selected,
                            compact = true,
                        )
                    }
                }
                ModelsActionPill(
                    label = stringResource(R.string.spacepro_workbench_refresh),
                    onClick = { actions.onRefresh(hubGen, true) },
                    enabled = !controlsBusy,
                    tone = ModelsPillTone.Neutral,
                    compact = true,
                )
            }

            if (modelsState.feedbackKind != null || modelsState.feedbackErrorKind != null) {
                ModelsFeedbackBanner(
                    notice = modelsState.feedbackKind,
                    error = modelsState.feedbackErrorKind,
                    detail = modelsState.feedbackDetail,
                    onDismiss = { actions.onDismissFeedback(hubGen) },
                )
            }

            if (modelsState.loading && !modelsState.loaded) {
                Text(
                    text = stringResource(R.string.spacepro_models_loading),
                    style = spatialMetaStyle(),
                    color = PicoTheme.colorScheme.labelSecondary,
                )
                return@Column
            }

            when (activeTab) {
                SpatialAssistantModelsTab.ModelPicker -> ModelPickerTabBody(
                    hubGen = hubGen,
                    state = state,
                    modelsState = modelsState,
                    currentSetup = currentSetup,
                    isDemo = isDemo,
                    controlsBusy = controlsBusy,
                    draftModelId = draftModelId,
                    draftEffort = draftEffort,
                    customModelInput = customModelInput,
                    onDraftModelIdChange = {
                        draftModelId = it
                        customModelInput = ""
                    },
                    onDraftEffortChange = { draftEffort = it },
                    onCustomModelInputChange = {
                        customModelInput = it
                    },
                    actions = actions,
                )
                SpatialAssistantModelsTab.ModelRoles -> ModelRolesTabBody(
                    hubGen = hubGen,
                    modelsState = modelsState,
                    controlsBusy = controlsBusy,
                    managerMismatched = roleManagerMismatched,
                    editingRoleId = editingRoleId,
                    editRoleDraft = editRoleDraft,
                    createRoleExpanded = createRoleExpanded,
                    createRoleDraft = createRoleDraft,
                    confirmingDeleteRoleId = confirmingDeleteRoleId,
                    onDiscardManagerDraft = {
                        draftManager = modelsState.loadedManager
                        editingRoleId = null
                        createRoleExpanded = false
                        createRoleDraft = SpatialModelRoleDraft()
                        confirmingDeleteRoleId = null
                    },
                    onEditingRoleIdChange = { editingRoleId = it },
                    onEditRoleDraftChange = { editRoleDraft = it },
                    onCreateRoleExpandedChange = { createRoleExpanded = it },
                    onCreateRoleDraftChange = { createRoleDraft = it },
                    onConfirmingDeleteRoleIdChange = { confirmingDeleteRoleId = it },
                    actions = actions,
                )
                SpatialAssistantModelsTab.Readiness -> ReadinessTabBody(
                    hubGen = hubGen,
                    modelsState = modelsState,
                    controlsBusy = controlsBusy,
                    actions = actions,
                )
            }
        }
    }
}

@Composable
private fun ModelsFeedbackBanner(
    notice: SpatialAssistantModelsNoticeKind?,
    error: SpatialAssistantModelsErrorKind?,
    detail: String?,
    onDismiss: () -> Unit,
) {
    val palette = LocalSpatialPalette.current
    val isError = error != null
    val bg = if (isError) palette.dangerContainer else palette.selectedSurface
    val border = if (isError) palette.dangerAccent.copy(alpha = 0.45f) else palette.accent
    val titleColor = if (isError) {
        if (palette.isDark) Color(0xFFFFB4AE) else palette.dangerAccent
    } else {
        palette.strongAccentInk
    }
    val headline = when {
        error != null -> when (error) {
            SpatialAssistantModelsErrorKind.NotSupported -> stringResource(R.string.spacepro_models_err_unsupported)
            SpatialAssistantModelsErrorKind.RolesUnavailable -> stringResource(R.string.spacepro_models_err_roles_unavailable)
            SpatialAssistantModelsErrorKind.ReadinessUnavailable -> stringResource(R.string.spacepro_models_err_readiness_unavailable)
            SpatialAssistantModelsErrorKind.Forbidden -> stringResource(R.string.spacepro_models_err_forbidden)
            SpatialAssistantModelsErrorKind.Conflict -> stringResource(R.string.spacepro_models_err_conflict)
            SpatialAssistantModelsErrorKind.Refused -> stringResource(R.string.spacepro_models_err_refused)
            SpatialAssistantModelsErrorKind.ExplicitSwitchRequired -> stringResource(R.string.spacepro_models_err_explicit_switch)
            SpatialAssistantModelsErrorKind.SupervisionNotAllowed -> stringResource(R.string.spacepro_models_err_supervision_not_allowed)
            SpatialAssistantModelsErrorKind.SwitchUnsupported -> stringResource(R.string.spacepro_models_err_switch_unsupported)
            SpatialAssistantModelsErrorKind.InvalidRoleId -> stringResource(R.string.spacepro_models_err_invalid_role_id)
            SpatialAssistantModelsErrorKind.RoleLimitReached -> stringResource(R.string.spacepro_models_err_role_limit)
            SpatialAssistantModelsErrorKind.DuplicateRoleId -> stringResource(R.string.spacepro_models_err_duplicate_role_id)
            SpatialAssistantModelsErrorKind.InvalidLauncher -> stringResource(R.string.spacepro_models_err_invalid_launcher)
            SpatialAssistantModelsErrorKind.InvalidModel -> stringResource(R.string.spacepro_models_err_invalid_model)
            SpatialAssistantModelsErrorKind.InvalidRoleText -> stringResource(R.string.spacepro_models_err_invalid_role_text)
            SpatialAssistantModelsErrorKind.SystemRoleConstraint -> stringResource(R.string.spacepro_models_err_system_role)
            SpatialAssistantModelsErrorKind.NoActiveConversation -> stringResource(R.string.spacepro_models_err_no_conversation)
            SpatialAssistantModelsErrorKind.NoLastGood -> stringResource(R.string.spacepro_models_err_no_last_good)
            SpatialAssistantModelsErrorKind.Offline -> stringResource(R.string.spacepro_models_err_offline)
            SpatialAssistantModelsErrorKind.Failed -> stringResource(R.string.spacepro_models_err_failed)
        }
        notice != null -> when (notice) {
            SpatialAssistantModelsNoticeKind.ModelPickSaved -> stringResource(R.string.spacepro_models_notice_pick_saved)
            SpatialAssistantModelsNoticeKind.ModelPickPinned -> stringResource(R.string.spacepro_models_notice_pick_pinned)
            SpatialAssistantModelsNoticeKind.ModelPickUnpinned -> stringResource(R.string.spacepro_models_notice_pick_unpinned)
            SpatialAssistantModelsNoticeKind.ModelPickCleared -> stringResource(R.string.spacepro_models_notice_pick_cleared)
            SpatialAssistantModelsNoticeKind.LastGoodRestored -> stringResource(R.string.spacepro_models_notice_last_good_restored)
            SpatialAssistantModelsNoticeKind.SwitchSubmitted -> stringResource(R.string.spacepro_models_notice_switch_submitted)
            SpatialAssistantModelsNoticeKind.RoleSaved -> stringResource(R.string.spacepro_models_notice_role_saved)
            SpatialAssistantModelsNoticeKind.RoleDeleted -> stringResource(R.string.spacepro_models_notice_role_deleted)
            SpatialAssistantModelsNoticeKind.ReadinessProbed -> stringResource(R.string.spacepro_models_notice_readiness_probed)
            SpatialAssistantModelsNoticeKind.ReadinessDismissed -> stringResource(R.string.spacepro_models_notice_readiness_dismissed)
            SpatialAssistantModelsNoticeKind.ReadinessRestored -> stringResource(R.string.spacepro_models_notice_readiness_restored)
        }
        else -> ""
    }

    Row(
        modifier = Modifier
            .fillMaxWidth()
            .clip(RoundedCornerShape(SpatialTokens.ControlRadius))
            .background(bg)
            .border(1.dp, border, RoundedCornerShape(SpatialTokens.ControlRadius))
            .padding(horizontal = 12.dp, vertical = 10.dp),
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
        ModelsActionPill(
            label = stringResource(R.string.spacepro_close),
            onClick = onDismiss,
            compact = true,
        )
    }
}

@OptIn(ExperimentalLayoutApi::class)
@Composable
private fun ModelPickerTabBody(
    hubGen: Long,
    state: SpatialUiState,
    modelsState: SpatialAssistantModelsState,
    currentSetup: PersonaModelPanel.Setup,
    isDemo: Boolean,
    controlsBusy: Boolean,
    draftModelId: String,
    draftEffort: String,
    customModelInput: String,
    onDraftModelIdChange: (String) -> Unit,
    onDraftEffortChange: (String) -> Unit,
    onCustomModelInputChange: (String) -> Unit,
    actions: AssistantModelsActions,
) {
    val palette = LocalSpatialPalette.current
    val activeSession = state.activeAssistantSession
    val pickSupported = isDemo || PersonaModelPanel.MODEL_PICK in state.hubFeatures
    val pinSupported = isDemo || PersonaModelPanel.PICK_PIN in state.hubFeatures
    val hasActivePick = !activeSession?.modelPick?.launcher.isNullOrBlank()
    val isPinned = activeSession?.modelPick?.pinned == true

    // 1. Active conversation setup card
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
                text = activeSession?.title?.takeIf(String::isNotBlank)
                    ?: stringResource(R.string.spacepro_models_active_chat_fallback),
                style = spatialBodyStyle().copy(fontWeight = FontWeight.SemiBold),
                color = PicoTheme.colorScheme.labelPrimary,
                maxLines = 1,
                overflow = TextOverflow.Ellipsis,
                modifier = Modifier.weight(1f),
            )
            val sourceLabel = when (currentSetup.source) {
                PersonaModelPanel.Source.Pick -> stringResource(R.string.spacepro_models_source_pick)
                PersonaModelPanel.Source.Default -> stringResource(R.string.spacepro_models_source_default)
                PersonaModelPanel.Source.Own -> stringResource(R.string.spacepro_models_source_own)
            }
            ModelsBadgePill(
                text = sourceLabel,
                containerColor = if (currentSetup.source == PersonaModelPanel.Source.Pick) palette.selectedSurface else palette.readingInset,
                contentColor = if (currentSetup.source == PersonaModelPanel.Source.Pick) palette.strongAccentInk else palette.secondaryInk,
            )
            if (isPinned) {
                ModelsBadgePill(
                    text = stringResource(R.string.spacepro_models_pinned_badge),
                    containerColor = palette.selectedSurface,
                    contentColor = palette.strongAccentInk,
                )
            }
        }
        val activeLauncherTitle = modelsState.launcherList?.launchers
            ?.firstOrNull { it.name == currentSetup.provider }
            ?.title
            ?: currentSetup.provider
        val setupSummary = listOfNotNull(
            activeLauncherTitle.takeIf(String::isNotBlank),
            currentSetup.model?.takeIf(String::isNotBlank) ?: stringResource(R.string.spacepro_models_launcher_default),
            currentSetup.effort?.takeIf(String::isNotBlank),
        ).joinToString(" · ")
        Text(
            text = stringResource(R.string.spacepro_models_current_setup_fmt, setupSummary),
            style = spatialMetaStyle(),
            color = palette.strongAccentInk,
        )
        if (hasActivePick) {
            FlowRow(
                horizontalArrangement = Arrangement.spacedBy(8.dp),
                verticalArrangement = Arrangement.spacedBy(8.dp),
            ) {
                if (pinSupported) {
                    ModelsActionPill(
                        label = stringResource(
                            if (isPinned) R.string.spacepro_models_unpin_cta else R.string.spacepro_models_pin_cta,
                        ),
                        onClick = { actions.onToggleModelPickPinned(!isPinned, hubGen) },
                        enabled = !controlsBusy,
                        tone = ModelsPillTone.Neutral,
                        compact = true,
                    )
                }
                if (pickSupported) {
                    ModelsActionPill(
                        label = stringResource(R.string.spacepro_models_follow_default_cta),
                        onClick = { actions.onClearModelPick(hubGen) },
                        enabled = !controlsBusy,
                        tone = ModelsPillTone.Neutral,
                        compact = true,
                    )
                }
            }
        }
    }

    // 2. Pending explicit cross-engine / runtime switch confirmation
    modelsState.pendingSwitch?.let { pending ->
        PendingSwitchConfirmCard(
            pending = pending,
            submitting = modelsState.switchSubmitting,
            controlsBusy = controlsBusy,
            onConfirm = { actions.onConfirmPendingSwitch(hubGen) },
            onCancel = { actions.onCancelPendingSwitch(hubGen) },
        )
    }

    // 3. Launcher + Model + Effort selection
    val launchers = modelsState.launcherList?.launchers.orEmpty()
    val unavailable = modelsState.launcherList?.unavailable.orEmpty()
    val selectedLauncher = launchers.firstOrNull { it.name == modelsState.selectedLauncherName }
        ?: launchers.firstOrNull()
    val requiresSwitch = activeSession != null && selectedLauncher != null &&
        SpatialAssistantModelsModel.requiresExplicitSwitch(activeSession, selectedLauncher)

    Column(
        modifier = Modifier
            .fillMaxWidth()
            .clip(RoundedCornerShape(SpatialTokens.ControlRadius))
            .background(palette.controlFill)
            .border(1.dp, palette.subtleBorder, RoundedCornerShape(SpatialTokens.ControlRadius))
            .padding(horizontal = 14.dp, vertical = 12.dp),
        verticalArrangement = Arrangement.spacedBy(10.dp),
    ) {
        Text(
            text = stringResource(R.string.spacepro_models_launchers_label),
            style = spatialMetaStyle().copy(fontWeight = FontWeight.SemiBold),
            color = palette.secondaryInk,
        )
        if (launchers.isEmpty()) {
            Text(
                text = stringResource(R.string.spacepro_models_launchers_empty),
                style = spatialMetaStyle(),
                color = PicoTheme.colorScheme.labelSecondary,
            )
        } else {
            FlowRow(
                horizontalArrangement = Arrangement.spacedBy(8.dp),
                verticalArrangement = Arrangement.spacedBy(8.dp),
            ) {
                launchers.forEach { launcher ->
                    val isSel = launcher.name == selectedLauncher?.name
                    val label = if (launcher.health?.state in setOf("failing", "blocked")) {
                        "${launcher.title} (!)"
                    } else {
                        launcher.title
                    }
                    ModelsActionPill(
                        label = label,
                        onClick = { actions.onSelectLauncher(launcher.name, false, hubGen) },
                        enabled = !controlsBusy,
                        tone = if (isSel) ModelsPillTone.Primary else ModelsPillTone.Neutral,
                        isSelected = isSel,
                        compact = true,
                    )
                }
            }
        }

        val launcherModels = modelsState.selectedLauncherModels
        if (modelsState.launcherModelsLoading) {
            Text(
                text = stringResource(R.string.spacepro_models_loading_models),
                style = spatialMetaStyle(),
                color = PicoTheme.colorScheme.labelSecondary,
            )
        } else if (selectedLauncher != null) {
            if (!launcherModels?.locked.isNullOrBlank()) {
                Text(
                    text = stringResource(R.string.spacepro_models_locked_fmt, launcherModels.locked.orEmpty()),
                    style = spatialMetaStyle(),
                    color = palette.secondaryInk,
                )
            }
            val offeredModels = launcherModels?.models.orEmpty()
            if (offeredModels.isNotEmpty()) {
                Text(
                    text = stringResource(R.string.spacepro_models_model_list_label),
                    style = spatialMetaStyle().copy(fontWeight = FontWeight.SemiBold),
                    color = palette.secondaryInk,
                )
                FlowRow(
                    horizontalArrangement = Arrangement.spacedBy(8.dp),
                    verticalArrangement = Arrangement.spacedBy(8.dp),
                ) {
                    ModelsActionPill(
                        label = stringResource(R.string.spacepro_models_launcher_default),
                        onClick = {
                            onDraftModelIdChange("")
                            onDraftEffortChange("")
                        },
                        enabled = !controlsBusy,
                        tone = if (draftModelId.isBlank()) ModelsPillTone.Primary else ModelsPillTone.Neutral,
                        isSelected = draftModelId.isBlank(),
                        compact = true,
                    )
                    offeredModels.forEach { m ->
                        val isSel = draftModelId == m.id
                        val text = if (m.isDefault) {
                            stringResource(R.string.spacepro_models_model_default_fmt, m.label)
                        } else {
                            m.label
                        }
                        ModelsActionPill(
                            label = text,
                            onClick = {
                                onDraftModelIdChange(m.id)
                                val efforts = m.selectableEfforts
                                if (draftEffort.isNotBlank() && draftEffort !in efforts) {
                                    onDraftEffortChange(m.defaultEffort.orEmpty())
                                }
                            },
                            enabled = !controlsBusy,
                            tone = if (isSel) ModelsPillTone.Primary else ModelsPillTone.Neutral,
                            isSelected = isSel,
                            compact = true,
                        )
                    }
                }

                val selectedAgentModel = offeredModels.firstOrNull { it.id == draftModelId }
                    ?: offeredModels.firstOrNull { it.isDefault }
                val efforts = if (launcherModels?.effortRule == "none") {
                    emptyList()
                } else {
                    selectedAgentModel?.selectableEfforts.orEmpty()
                }
                if (efforts.isNotEmpty()) {
                    Text(
                        text = stringResource(R.string.spacepro_models_effort_label),
                        style = spatialMetaStyle().copy(fontWeight = FontWeight.SemiBold),
                        color = palette.secondaryInk,
                    )
                    FlowRow(
                        horizontalArrangement = Arrangement.spacedBy(8.dp),
                        verticalArrangement = Arrangement.spacedBy(8.dp),
                    ) {
                        ModelsActionPill(
                            label = stringResource(R.string.spacepro_models_effort_default),
                            onClick = { onDraftEffortChange("") },
                            enabled = !controlsBusy,
                            tone = if (draftEffort.isBlank()) ModelsPillTone.Primary else ModelsPillTone.Neutral,
                            isSelected = draftEffort.isBlank(),
                            compact = true,
                        )
                        efforts.forEach { ef ->
                            val isSel = draftEffort == ef
                            ModelsActionPill(
                                label = localizedEffortLabel(ef),
                                onClick = { onDraftEffortChange(ef) },
                                enabled = !controlsBusy,
                                tone = if (isSel) ModelsPillTone.Primary else ModelsPillTone.Neutral,
                                isSelected = isSel,
                                compact = true,
                            )
                        }
                    }
                }
            }

            if (SpatialAssistantModelsModel.allowsTypedModel(state.hubFeatures, launcherModels, isDemo)) {
                TextField(
                    value = customModelInput,
                    onValueChange = onCustomModelInputChange,
                    placeholder = { Text(stringResource(R.string.spacepro_models_custom_model_hint)) },
                    singleLine = true,
                    enabled = !controlsBusy,
                    modifier = Modifier.fillMaxWidth(),
                )
            }

            Row(
                modifier = Modifier.fillMaxWidth(),
                horizontalArrangement = Arrangement.spacedBy(8.dp),
                verticalAlignment = Alignment.CenterVertically,
            ) {
                ModelsActionPill(
                    label = stringResource(
                        if (requiresSwitch) R.string.spacepro_models_prepare_switch_cta else R.string.spacepro_models_apply_pick_cta,
                    ),
                    onClick = {
                        val effectiveModel = customModelInput.trim().ifEmpty { draftModelId }
                        actions.onApplyModelPick(
                            selectedLauncher.name,
                            effectiveModel.takeIf(String::isNotBlank),
                            draftEffort.takeIf(String::isNotBlank),
                            hubGen,
                        )
                    },
                    enabled = !controlsBusy && pickSupported && activeSession != null,
                    tone = ModelsPillTone.Primary,
                    compact = true,
                )
                ModelsActionPill(
                    label = stringResource(R.string.spacepro_models_refresh_models_cta),
                    onClick = { actions.onSelectLauncher(selectedLauncher.name, true, hubGen) },
                    enabled = !controlsBusy,
                    tone = ModelsPillTone.Neutral,
                    compact = true,
                )
            }
        }
    }

    // 4. Last good working model recovery card
    modelsState.lastGood?.let { lastGood ->
        val summaryText = listOfNotNull(
            lastGood.launcher.takeIf(String::isNotBlank),
            lastGood.spec.model?.takeIf(String::isNotBlank),
            lastGood.spec.effort?.takeIf(String::isNotBlank),
        ).joinToString(" · ")
        Row(
            modifier = Modifier
                .fillMaxWidth()
                .clip(RoundedCornerShape(SpatialTokens.ControlRadius))
                .background(palette.controlFill)
                .border(1.dp, palette.subtleBorder, RoundedCornerShape(SpatialTokens.ControlRadius))
                .padding(horizontal = 14.dp, vertical = 10.dp),
            verticalAlignment = Alignment.CenterVertically,
            horizontalArrangement = Arrangement.spacedBy(10.dp),
        ) {
            Column(modifier = Modifier.weight(1f), verticalArrangement = Arrangement.spacedBy(2.dp)) {
                Text(
                    text = stringResource(R.string.spacepro_models_last_good_title),
                    style = spatialMetaStyle().copy(fontWeight = FontWeight.SemiBold),
                    color = PicoTheme.colorScheme.labelPrimary,
                )
                Text(
                    text = summaryText.ifBlank { stringResource(R.string.spacepro_models_launcher_default) },
                    style = spatialMetaStyle(),
                    color = palette.secondaryInk,
                )
            }
            ModelsActionPill(
                label = stringResource(R.string.spacepro_models_restore_last_good_cta),
                onClick = { actions.onRestoreLastGood(hubGen) },
                enabled = !controlsBusy && activeSession != null,
                tone = ModelsPillTone.Neutral,
                compact = true,
            )
        }
    }

    // 5. Unavailable launchers with hub reasons
    if (unavailable.isNotEmpty()) {
        Column(
            modifier = Modifier
                .fillMaxWidth()
                .clip(RoundedCornerShape(SpatialTokens.ControlRadius))
                .background(palette.readingInset)
                .border(1.dp, palette.subtleBorder, RoundedCornerShape(SpatialTokens.ControlRadius))
                .padding(horizontal = 14.dp, vertical = 10.dp),
            verticalArrangement = Arrangement.spacedBy(6.dp),
        ) {
            Text(
                text = stringResource(R.string.spacepro_models_unavailable_title, unavailable.size),
                style = spatialMetaStyle().copy(fontWeight = FontWeight.SemiBold),
                color = palette.secondaryInk,
            )
            unavailable.forEach { item ->
                Text(
                    text = "${item.title} — ${item.reason.ifBlank { item.code }}",
                    style = spatialMetaStyle(),
                    color = palette.secondaryInk,
                    maxLines = 2,
                    overflow = TextOverflow.Ellipsis,
                )
            }
        }
    }
}

@Composable
private fun PendingSwitchConfirmCard(
    pending: SpatialPendingSwitch,
    submitting: Boolean,
    controlsBusy: Boolean,
    onConfirm: () -> Unit,
    onCancel: () -> Unit,
) {
    val palette = LocalSpatialPalette.current
    val targetDesc = listOfNotNull(
        pending.targetLauncherTitle,
        pending.targetPick.model?.takeIf(String::isNotBlank),
        pending.targetPick.effort?.takeIf(String::isNotBlank),
    ).joinToString(" · ")
    Column(
        modifier = Modifier
            .fillMaxWidth()
            .clip(RoundedCornerShape(SpatialTokens.ControlRadius))
            .background(palette.selectedSurface)
            .border(1.dp, palette.accent, RoundedCornerShape(SpatialTokens.ControlRadius))
            .padding(horizontal = 14.dp, vertical = 12.dp),
        verticalArrangement = Arrangement.spacedBy(8.dp),
    ) {
        Text(
            text = stringResource(R.string.spacepro_models_switch_confirm_title),
            style = spatialBodyStyle().copy(fontWeight = FontWeight.SemiBold),
            color = palette.strongAccentInk,
        )
        Text(
            text = stringResource(R.string.spacepro_models_switch_confirm_body_fmt, targetDesc),
            style = spatialMetaStyle(),
            color = palette.primaryInk,
        )
        Row(horizontalArrangement = Arrangement.spacedBy(8.dp)) {
            ModelsActionPill(
                label = stringResource(
                    if (submitting) R.string.spacepro_models_switching else R.string.spacepro_models_switch_confirm_cta,
                ),
                onClick = onConfirm,
                enabled = !controlsBusy && !submitting,
                tone = ModelsPillTone.Primary,
                compact = true,
            )
            ModelsActionPill(
                label = stringResource(R.string.spacepro_cancel),
                onClick = onCancel,
                enabled = !submitting,
                tone = ModelsPillTone.Neutral,
                compact = true,
            )
        }
    }
}

@OptIn(ExperimentalLayoutApi::class)
@Composable
private fun ModelRolesTabBody(
    hubGen: Long,
    modelsState: SpatialAssistantModelsState,
    controlsBusy: Boolean,
    managerMismatched: Boolean,
    editingRoleId: String?,
    editRoleDraft: SpatialModelRoleDraft,
    createRoleExpanded: Boolean,
    createRoleDraft: SpatialModelRoleDraft,
    confirmingDeleteRoleId: String?,
    onDiscardManagerDraft: () -> Unit,
    onEditingRoleIdChange: (String?) -> Unit,
    onEditRoleDraftChange: (SpatialModelRoleDraft) -> Unit,
    onCreateRoleExpandedChange: (Boolean) -> Unit,
    onCreateRoleDraftChange: (SpatialModelRoleDraft) -> Unit,
    onConfirmingDeleteRoleIdChange: (String?) -> Unit,
    actions: AssistantModelsActions,
) {
    val palette = LocalSpatialPalette.current

    if (modelsState.rolesForbidden) {
        Text(
            text = stringResource(R.string.spacepro_models_err_forbidden),
            style = spatialMetaStyle(),
            color = palette.dangerAccent,
        )
        return
    }
    val rolesView = modelsState.rolesView
    if (!modelsState.rolesSupported || rolesView == null) {
        Text(
            text = stringResource(R.string.spacepro_models_err_roles_unavailable),
            style = spatialMetaStyle(),
            color = PicoTheme.colorScheme.labelSecondary,
        )
        return
    }

    val orderedRoles = remember(rolesView) { SpatialAssistantModelsModel.orderedRoles(rolesView) }
    val customCount = remember(rolesView) { SpatialAssistantModelsModel.customRoleCount(rolesView) }
    val launchers = modelsState.launcherList?.launchers.orEmpty()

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
                    text = stringResource(R.string.spacepro_models_manager_changed_banner),
                    style = spatialMetaStyle().copy(fontWeight = FontWeight.SemiBold),
                    color = if (palette.isDark) Color(0xFFFFB4AE) else palette.dangerAccent,
                )
                ModelsActionPill(
                    label = stringResource(R.string.spacepro_models_manager_discard_cta),
                    onClick = onDiscardManagerDraft,
                    enabled = !controlsBusy,
                    tone = ModelsPillTone.DangerSolid,
                    compact = true,
                )
            }
        }

        Row(
            modifier = Modifier.fillMaxWidth(),
            verticalAlignment = Alignment.CenterVertically,
            horizontalArrangement = Arrangement.spacedBy(8.dp),
        ) {
            Text(
                text = stringResource(R.string.spacepro_models_roles_count_fmt, customCount, MODEL_ROLE_LIMIT),
                style = spatialMetaStyle(),
                color = palette.secondaryInk,
                modifier = Modifier.weight(1f),
            )
            val effDefault = rolesView.effectiveDefaultRole?.takeIf(String::isNotBlank) ?: rolesView.defaultRole
            if (!effDefault.isNullOrBlank()) {
                ModelsBadgePill(
                    text = stringResource(R.string.spacepro_models_roles_default_fmt, effDefault),
                    containerColor = palette.selectedSurface,
                    contentColor = palette.strongAccentInk,
                )
            }
        }

        orderedRoles.forEach { (id, role) ->
            val isEditing = editingRoleId == id
            val isConfirmingDelete = confirmingDeleteRoleId == id
            val lockedByOtherEdit = editingRoleId != null && editingRoleId != id
            ModelRoleCard(
                id = id,
                role = role,
                isDefault = rolesView.defaultRole == id,
                launchers = launchers,
                isEditing = isEditing,
                editDraft = if (isEditing) editRoleDraft else SpatialModelRoleDraft(),
                isConfirmingDelete = isConfirmingDelete,
                controlsBusy = controlsBusy || managerMismatched,
                editSwitchLocked = lockedByOtherEdit,
                onStartEdit = {
                    onConfirmingDeleteRoleIdChange(null)
                    onEditingRoleIdChange(id)
                    onEditRoleDraftChange(
                        SpatialAssistantModelsModel.draftFromRole(id, role, rolesView.defaultRole == id),
                    )
                },
                onEditDraftChange = onEditRoleDraftChange,
                onSaveEdit = { actions.onSaveModelRole(id, editRoleDraft, hubGen) },
                onCancelEdit = { onEditingRoleIdChange(null) },
                onRequestDelete = {
                    onEditingRoleIdChange(null)
                    onConfirmingDeleteRoleIdChange(id)
                },
                onConfirmDelete = {
                    onConfirmingDeleteRoleIdChange(null)
                    actions.onDeleteModelRole(id, hubGen)
                },
                onCancelDelete = { onConfirmingDeleteRoleIdChange(null) },
            )
        }

        // Create new worker role collapsible block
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
                    text = stringResource(R.string.spacepro_models_role_create_title),
                    style = spatialBodyStyle().copy(fontWeight = FontWeight.SemiBold),
                    color = PicoTheme.colorScheme.labelPrimary,
                    modifier = Modifier.weight(1f),
                )
                ModelsActionPill(
                    label = stringResource(
                        if (createRoleExpanded) R.string.spacepro_close else R.string.spacepro_models_role_create_toggle,
                    ),
                    onClick = { onCreateRoleExpandedChange(!createRoleExpanded) },
                    enabled = !controlsBusy && !managerMismatched && (createRoleExpanded || customCount < MODEL_ROLE_LIMIT),
                    tone = if (createRoleExpanded) ModelsPillTone.Neutral else ModelsPillTone.Primary,
                    compact = true,
                )
            }
            if (createRoleExpanded) {
                ModelRoleEditorForm(
                    draft = createRoleDraft,
                    isSystemRole = false,
                    launchers = launchers,
                    enabled = !controlsBusy && !managerMismatched,
                    onDraftChange = onCreateRoleDraftChange,
                )
                Row(horizontalArrangement = Arrangement.spacedBy(8.dp)) {
                    ModelsActionPill(
                        label = stringResource(R.string.spacepro_models_role_create_cta),
                        onClick = { actions.onSaveModelRole(null, createRoleDraft, hubGen) },
                        enabled = !controlsBusy && !managerMismatched,
                        tone = ModelsPillTone.Primary,
                        compact = true,
                    )
                    ModelsActionPill(
                        label = stringResource(R.string.spacepro_cancel),
                        onClick = {
                            onCreateRoleDraftChange(SpatialModelRoleDraft())
                            onCreateRoleExpandedChange(false)
                        },
                        enabled = !controlsBusy,
                        tone = ModelsPillTone.Neutral,
                        compact = true,
                    )
                }
            }
        }
    }
}

@OptIn(ExperimentalLayoutApi::class)
@Composable
private fun ModelRoleCard(
    id: String,
    role: ModelRole,
    isDefault: Boolean,
    launchers: List<AgentLauncher>,
    isEditing: Boolean,
    editDraft: SpatialModelRoleDraft,
    isConfirmingDelete: Boolean,
    controlsBusy: Boolean,
    editSwitchLocked: Boolean,
    onStartEdit: () -> Unit,
    onEditDraftChange: (SpatialModelRoleDraft) -> Unit,
    onSaveEdit: () -> Unit,
    onCancelEdit: () -> Unit,
    onRequestDelete: () -> Unit,
    onConfirmDelete: () -> Unit,
    onCancelDelete: () -> Unit,
) {
    val palette = LocalSpatialPalette.current
    val isSystem = role.isSystem(id)
    val title = role.tier.displayName?.takeIf(String::isNotBlank) ?: id
    val bindingSummary = if (isSystem && role.inherit) {
        val eff = role.resolved
        val resolvedText = listOfNotNull(
            eff?.provider?.takeIf(String::isNotBlank),
            eff?.model?.takeIf(String::isNotBlank),
            eff?.effort?.takeIf(String::isNotBlank),
        ).joinToString(" · ")
        if (resolvedText.isNotBlank()) {
            stringResource(R.string.spacepro_models_role_inherit_resolved_fmt, resolvedText)
        } else {
            stringResource(R.string.spacepro_models_role_inherit_badge)
        }
    } else {
        listOfNotNull(
            role.tier.launcher.takeIf(String::isNotBlank),
            role.tier.model?.takeIf(String::isNotBlank),
            role.tier.effort?.takeIf(String::isNotBlank),
        ).joinToString(" · ")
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
                text = "$title (@$id)",
                style = spatialBodyStyle().copy(fontWeight = FontWeight.SemiBold),
                color = PicoTheme.colorScheme.labelPrimary,
                maxLines = 1,
                overflow = TextOverflow.Ellipsis,
                modifier = Modifier.weight(1f),
            )
            if (isSystem) {
                ModelsBadgePill(
                    text = stringResource(R.string.spacepro_models_role_system_badge),
                    containerColor = palette.readingInset,
                    contentColor = palette.secondaryInk,
                )
            }
            if (isDefault) {
                ModelsBadgePill(
                    text = stringResource(R.string.spacepro_models_role_default_badge),
                    containerColor = palette.selectedSurface,
                    contentColor = palette.strongAccentInk,
                )
            }
            if (role.tier.readonly == true) {
                ModelsBadgePill(
                    text = stringResource(R.string.spacepro_models_role_readonly_badge),
                    containerColor = palette.selectedSurface,
                    contentColor = palette.strongAccentInk,
                )
            }
            if (role.tier.delegationMode == "always") {
                ModelsBadgePill(
                    text = stringResource(R.string.spacepro_models_role_always_delegate_badge),
                    containerColor = palette.readingInset,
                    contentColor = palette.primaryInk,
                )
            }
        }

        if (bindingSummary.isNotBlank()) {
            Text(
                text = bindingSummary,
                style = spatialMetaStyle(),
                color = palette.strongAccentInk,
            )
        }
        if (!role.tier.description.isNullOrBlank()) {
            Text(
                text = role.tier.description.orEmpty(),
                style = spatialMetaStyle(),
                color = palette.secondaryInk,
                maxLines = 2,
                overflow = TextOverflow.Ellipsis,
            )
        }

        if (isEditing) {
            ModelRoleEditorForm(
                draft = editDraft,
                isSystemRole = isSystem,
                launchers = launchers,
                enabled = !controlsBusy,
                onDraftChange = onEditDraftChange,
            )
            Row(horizontalArrangement = Arrangement.spacedBy(8.dp)) {
                ModelsActionPill(
                    label = stringResource(R.string.spacepro_memory_save),
                    onClick = onSaveEdit,
                    enabled = !controlsBusy,
                    tone = ModelsPillTone.Primary,
                    compact = true,
                )
                ModelsActionPill(
                    label = stringResource(R.string.spacepro_cancel),
                    onClick = onCancelEdit,
                    enabled = !controlsBusy,
                    tone = ModelsPillTone.Neutral,
                    compact = true,
                )
            }
            return
        }

        if (isConfirmingDelete && !isSystem) {
            Column(
                modifier = Modifier
                    .fillMaxWidth()
                    .clip(RoundedCornerShape(SpatialTokens.ControlRadius))
                    .background(palette.dangerContainer)
                    .border(1.dp, palette.dangerAccent.copy(alpha = 0.45f), RoundedCornerShape(SpatialTokens.ControlRadius))
                    .padding(horizontal = 12.dp, vertical = 10.dp),
                verticalArrangement = Arrangement.spacedBy(8.dp),
            ) {
                Text(
                    text = stringResource(R.string.spacepro_models_role_delete_confirm_fmt, id),
                    style = spatialMetaStyle().copy(fontWeight = FontWeight.SemiBold),
                    color = if (palette.isDark) Color(0xFFFFB4AE) else palette.dangerAccent,
                )
                Row(horizontalArrangement = Arrangement.spacedBy(8.dp)) {
                    ModelsActionPill(
                        label = stringResource(R.string.spacepro_models_role_delete_confirm_cta),
                        onClick = onConfirmDelete,
                        enabled = !controlsBusy,
                        tone = ModelsPillTone.DangerSolid,
                        compact = true,
                    )
                    ModelsActionPill(
                        label = stringResource(R.string.spacepro_cancel),
                        onClick = onCancelDelete,
                        enabled = !controlsBusy,
                        tone = ModelsPillTone.Neutral,
                        compact = true,
                    )
                }
            }
            return
        }

        Row(
            horizontalArrangement = Arrangement.spacedBy(8.dp),
            verticalAlignment = Alignment.CenterVertically,
        ) {
            ModelsActionPill(
                label = stringResource(R.string.spacepro_memory_edit),
                onClick = onStartEdit,
                enabled = !controlsBusy && !editSwitchLocked,
                tone = ModelsPillTone.Neutral,
                compact = true,
            )
            if (!isSystem) {
                Spacer(modifier = Modifier.width(SpatialTokens.DestructiveGap - 8.dp))
                ModelsActionPill(
                    label = stringResource(R.string.spacepro_memory_delete),
                    onClick = onRequestDelete,
                    enabled = !controlsBusy && !editSwitchLocked,
                    tone = ModelsPillTone.DangerSubtle,
                    compact = true,
                )
            }
        }
    }
}

@OptIn(ExperimentalLayoutApi::class)
@Composable
private fun ModelRoleEditorForm(
    draft: SpatialModelRoleDraft,
    isSystemRole: Boolean,
    launchers: List<AgentLauncher>,
    enabled: Boolean,
    onDraftChange: (SpatialModelRoleDraft) -> Unit,
) {
    Column(
        modifier = Modifier.fillMaxWidth(),
        verticalArrangement = Arrangement.spacedBy(8.dp),
    ) {
        if (!isSystemRole) {
            TextField(
                value = draft.id,
                onValueChange = { onDraftChange(draft.copy(id = it)) },
                placeholder = { Text(stringResource(R.string.spacepro_models_role_field_id_hint)) },
                singleLine = true,
                enabled = enabled,
                modifier = Modifier.fillMaxWidth(),
            )
        }
        TextField(
            value = draft.displayName,
            onValueChange = { onDraftChange(draft.copy(displayName = it)) },
            placeholder = { Text(stringResource(R.string.spacepro_models_role_field_name_hint)) },
            singleLine = true,
            enabled = enabled,
            modifier = Modifier.fillMaxWidth(),
        )
        TextField(
            value = draft.description,
            onValueChange = { onDraftChange(draft.copy(description = it)) },
            placeholder = { Text(stringResource(R.string.spacepro_models_role_field_desc_hint)) },
            singleLine = true,
            enabled = enabled,
            modifier = Modifier.fillMaxWidth(),
        )
        if (isSystemRole) {
            ModelsActionPill(
                label = stringResource(
                    if (draft.inherit) R.string.spacepro_models_role_inherit_on else R.string.spacepro_models_role_inherit_off,
                ),
                onClick = { onDraftChange(draft.copy(inherit = !draft.inherit)) },
                enabled = enabled,
                tone = if (draft.inherit) ModelsPillTone.Primary else ModelsPillTone.Neutral,
                isSelected = draft.inherit,
                compact = true,
            )
        }
        if (!isSystemRole || !draft.inherit) {
            if (launchers.isNotEmpty()) {
                FlowRow(
                    horizontalArrangement = Arrangement.spacedBy(8.dp),
                    verticalArrangement = Arrangement.spacedBy(8.dp),
                ) {
                    launchers.filterNot { SpatialAssistantModelsModel.isExternalLauncher(it.name) }.forEach { l ->
                        val isSel = draft.launcher == l.name
                        ModelsActionPill(
                            label = l.title,
                            onClick = { onDraftChange(draft.copy(launcher = l.name)) },
                            enabled = enabled,
                            tone = if (isSel) ModelsPillTone.Primary else ModelsPillTone.Neutral,
                            isSelected = isSel,
                            compact = true,
                        )
                    }
                }
            }
            TextField(
                value = draft.launcher,
                onValueChange = { onDraftChange(draft.copy(launcher = it)) },
                placeholder = { Text(stringResource(R.string.spacepro_models_role_field_launcher_hint)) },
                singleLine = true,
                enabled = enabled,
                modifier = Modifier.fillMaxWidth(),
            )
            TextField(
                value = draft.model,
                onValueChange = { onDraftChange(draft.copy(model = it)) },
                placeholder = { Text(stringResource(R.string.spacepro_models_role_field_model_hint)) },
                singleLine = true,
                enabled = enabled,
                modifier = Modifier.fillMaxWidth(),
            )
            TextField(
                value = draft.effort,
                onValueChange = { onDraftChange(draft.copy(effort = it)) },
                placeholder = { Text(stringResource(R.string.spacepro_models_role_field_effort_hint)) },
                singleLine = true,
                enabled = enabled,
                modifier = Modifier.fillMaxWidth(),
            )
        }
        if (!isSystemRole) {
            FlowRow(
                horizontalArrangement = Arrangement.spacedBy(8.dp),
                verticalArrangement = Arrangement.spacedBy(8.dp),
            ) {
                ModelsActionPill(
                    label = stringResource(
                        if (draft.isDefault) R.string.spacepro_models_role_default_on else R.string.spacepro_models_role_default_off,
                    ),
                    onClick = { onDraftChange(draft.copy(isDefault = !draft.isDefault)) },
                    enabled = enabled,
                    tone = if (draft.isDefault) ModelsPillTone.Primary else ModelsPillTone.Neutral,
                    isSelected = draft.isDefault,
                    compact = true,
                )
                ModelsActionPill(
                    label = stringResource(
                        if (draft.readonly) R.string.spacepro_models_role_readonly_on else R.string.spacepro_models_role_readonly_off,
                    ),
                    onClick = { onDraftChange(draft.copy(readonly = !draft.readonly)) },
                    enabled = enabled,
                    tone = if (draft.readonly) ModelsPillTone.Primary else ModelsPillTone.Neutral,
                    isSelected = draft.readonly,
                    compact = true,
                )
                ModelsActionPill(
                    label = stringResource(
                        if (draft.alwaysDelegate) R.string.spacepro_models_role_delegate_on else R.string.spacepro_models_role_delegate_off,
                    ),
                    onClick = { onDraftChange(draft.copy(alwaysDelegate = !draft.alwaysDelegate)) },
                    enabled = enabled,
                    tone = if (draft.alwaysDelegate) ModelsPillTone.Primary else ModelsPillTone.Neutral,
                    isSelected = draft.alwaysDelegate,
                    compact = true,
                )
            }
        }
    }
}

@OptIn(ExperimentalLayoutApi::class)
@Composable
private fun ReadinessTabBody(
    hubGen: Long,
    modelsState: SpatialAssistantModelsState,
    controlsBusy: Boolean,
    actions: AssistantModelsActions,
) {
    val palette = LocalSpatialPalette.current
    if (modelsState.readinessForbidden) {
        Text(
            text = stringResource(R.string.spacepro_models_err_forbidden),
            style = spatialMetaStyle(),
            color = palette.dangerAccent,
        )
        return
    }
    val readiness = modelsState.readiness
    if (!modelsState.readinessSupported || readiness == null) {
        Text(
            text = stringResource(R.string.spacepro_models_err_readiness_unavailable),
            style = spatialMetaStyle(),
            color = PicoTheme.colorScheme.labelSecondary,
        )
        return
    }

    val blocking = remember(readiness) { readiness.blockingStep() }
    val modeLabel = when (readiness.mode) {
        AssistantReadiness.FULL -> stringResource(R.string.spacepro_models_readiness_mode_full)
        AssistantReadiness.SETUP -> stringResource(R.string.spacepro_models_readiness_mode_setup)
        AssistantReadiness.CHAT_ONLY -> stringResource(R.string.spacepro_models_readiness_mode_chat_only)
        else -> readiness.mode
    }
    val okBg = if (palette.isDark) Color(0xFF1F3B2B) else Color(0xFFE1F5E8)
    val okFg = if (palette.isDark) Color(0xFF7BE0A0) else Color(0xFF156E37)

    Column(
        modifier = Modifier.fillMaxWidth(),
        verticalArrangement = Arrangement.spacedBy(SpatialTokens.GapMin),
    ) {
        // Overview header + action controls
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
                    text = readiness.machine?.name?.takeIf(String::isNotBlank)
                        ?: readiness.machine?.id?.takeIf(String::isNotBlank)
                        ?: stringResource(R.string.spacepro_models_readiness_title),
                    style = spatialBodyStyle().copy(fontWeight = FontWeight.SemiBold),
                    color = PicoTheme.colorScheme.labelPrimary,
                    maxLines = 1,
                    overflow = TextOverflow.Ellipsis,
                    modifier = Modifier.weight(1f),
                )
                ModelsBadgePill(
                    text = modeLabel,
                    containerColor = if (readiness.ready) okBg else palette.dangerContainer,
                    contentColor = if (readiness.ready) okFg else {
                        if (palette.isDark) Color(0xFFFFB4AE) else palette.dangerAccent
                    },
                )
                if (readiness.dismissed) {
                    ModelsBadgePill(
                        text = stringResource(R.string.spacepro_models_readiness_dismissed_badge),
                        containerColor = palette.readingInset,
                        contentColor = palette.secondaryInk,
                    )
                }
            }
            if (readiness.launcher.isNotBlank()) {
                Text(
                    text = stringResource(R.string.spacepro_models_readiness_launcher_fmt, readiness.launcher),
                    style = spatialMetaStyle(),
                    color = palette.secondaryInk,
                )
            }
            if (blocking != null) {
                Text(
                    text = stringResource(
                        R.string.spacepro_models_readiness_blocking_fmt,
                        blocking.title?.takeIf(String::isNotBlank) ?: localizedReadinessStepTitle(blocking.id),
                    ),
                    style = spatialMetaStyle().copy(fontWeight = FontWeight.SemiBold),
                    color = if (palette.isDark) Color(0xFFFFB4AE) else palette.dangerAccent,
                )
            }
            FlowRow(
                horizontalArrangement = Arrangement.spacedBy(8.dp),
                verticalArrangement = Arrangement.spacedBy(8.dp),
            ) {
                ModelsActionPill(
                    label = stringResource(
                        if (modelsState.readinessProbing) {
                            R.string.spacepro_models_readiness_probing
                        } else {
                            R.string.spacepro_models_readiness_probe_cta
                        },
                    ),
                    onClick = { actions.onProbeReadiness(hubGen) },
                    enabled = !controlsBusy && !modelsState.readinessProbing,
                    tone = ModelsPillTone.Primary,
                    compact = true,
                )
                ModelsActionPill(
                    label = stringResource(
                        if (readiness.dismissed) {
                            R.string.spacepro_models_readiness_restore_cta
                        } else {
                            R.string.spacepro_models_readiness_dismiss_cta
                        },
                    ),
                    onClick = { actions.onSetReadinessDismissed(!readiness.dismissed, hubGen) },
                    enabled = !controlsBusy && !modelsState.readinessProbing,
                    tone = ModelsPillTone.Neutral,
                    compact = true,
                )
            }
        }

        // Probe result card
        readiness.probe?.let { probe ->
            val probeDetail = if (probe.ok) {
                val modelText = probe.model?.takeIf(String::isNotBlank) ?: probe.agent.orEmpty()
                val ms = probe.millis ?: 0L
                stringResource(R.string.spacepro_models_probe_ok_fmt, modelText, ms)
            } else {
                probe.error?.takeIf(String::isNotBlank)
                    ?: stringResource(R.string.spacepro_models_probe_failed)
            }
            Row(
                modifier = Modifier
                    .fillMaxWidth()
                    .clip(RoundedCornerShape(SpatialTokens.ControlRadius))
                    .background(if (probe.ok) okBg else palette.dangerContainer)
                    .border(
                        1.dp,
                        if (probe.ok) okFg.copy(alpha = 0.35f) else palette.dangerAccent.copy(alpha = 0.45f),
                        RoundedCornerShape(SpatialTokens.ControlRadius),
                    )
                    .padding(horizontal = 14.dp, vertical = 10.dp),
                verticalAlignment = Alignment.CenterVertically,
                horizontalArrangement = Arrangement.spacedBy(10.dp),
            ) {
                Text(
                    text = probeDetail,
                    style = spatialMetaStyle().copy(fontWeight = FontWeight.SemiBold),
                    color = if (probe.ok) okFg else {
                        if (palette.isDark) Color(0xFFFFB4AE) else palette.dangerAccent
                    },
                    modifier = Modifier.weight(1f),
                )
            }
        }

        // Individual checklist steps
        readiness.steps.forEach { step ->
            val (badgeLabel, badgeBg, badgeFg) = when (step.state) {
                ReadinessStep.OK -> Triple(
                    stringResource(R.string.spacepro_models_step_ok),
                    okBg,
                    okFg,
                )
                ReadinessStep.PROBLEM -> Triple(
                    stringResource(R.string.spacepro_models_step_problem),
                    palette.dangerContainer,
                    if (palette.isDark) Color(0xFFFFB4AE) else palette.dangerAccent,
                )
                ReadinessStep.TODO -> Triple(
                    stringResource(R.string.spacepro_models_step_todo),
                    palette.selectedSurface,
                    palette.strongAccentInk,
                )
                ReadinessStep.CHECKING -> Triple(
                    stringResource(R.string.spacepro_models_step_checking),
                    palette.selectedSurface,
                    palette.strongAccentInk,
                )
                ReadinessStep.SKIPPED -> Triple(
                    stringResource(R.string.spacepro_models_step_skipped),
                    palette.readingInset,
                    palette.secondaryInk,
                )
                else -> Triple(
                    stringResource(R.string.spacepro_models_step_unknown),
                    palette.readingInset,
                    palette.secondaryInk,
                )
            }
            Row(
                modifier = Modifier
                    .fillMaxWidth()
                    .clip(RoundedCornerShape(SpatialTokens.ControlRadius))
                    .background(palette.controlFill)
                    .border(1.dp, palette.subtleBorder, RoundedCornerShape(SpatialTokens.ControlRadius))
                    .padding(horizontal = 14.dp, vertical = 10.dp),
                verticalAlignment = Alignment.CenterVertically,
                horizontalArrangement = Arrangement.spacedBy(10.dp),
            ) {
                Column(modifier = Modifier.weight(1f), verticalArrangement = Arrangement.spacedBy(2.dp)) {
                    Text(
                        text = step.title?.takeIf(String::isNotBlank) ?: localizedReadinessStepTitle(step.id),
                        style = spatialBodyStyle().copy(fontWeight = FontWeight.SemiBold),
                        color = PicoTheme.colorScheme.labelPrimary,
                    )
                    val subtitle = listOfNotNull(
                        step.detail?.takeIf(String::isNotBlank),
                        step.version?.takeIf(String::isNotBlank)?.takeIf { step.detail?.contains(it) != true },
                    ).joinToString(" · ")
                    if (subtitle.isNotBlank()) {
                        Text(
                            text = subtitle,
                            style = spatialMetaStyle(),
                            color = palette.secondaryInk,
                            maxLines = 2,
                            overflow = TextOverflow.Ellipsis,
                        )
                    }
                }
                ModelsBadgePill(
                    text = badgeLabel,
                    containerColor = badgeBg,
                    contentColor = badgeFg,
                )
            }
        }
    }
}

@Composable
private fun localizedEffortLabel(effort: String): String = when (effort.lowercase()) {
    "low" -> stringResource(R.string.spacepro_models_effort_low)
    "medium" -> stringResource(R.string.spacepro_models_effort_medium)
    "high" -> stringResource(R.string.spacepro_models_effort_high)
    "max", "xhigh" -> stringResource(R.string.spacepro_models_effort_max)
    else -> effort
}

@Composable
private fun localizedReadinessStepTitle(stepId: String): String = when (stepId) {
    ReadinessStep.COMPUTER -> stringResource(R.string.spacepro_models_step_computer)
    ReadinessStep.CLAUDE -> stringResource(R.string.spacepro_models_step_launcher)
    ReadinessStep.MODEL -> stringResource(R.string.spacepro_models_step_model)
    ReadinessStep.FIRST_MESSAGE -> stringResource(R.string.spacepro_models_step_first_message)
    else -> stepId
}
