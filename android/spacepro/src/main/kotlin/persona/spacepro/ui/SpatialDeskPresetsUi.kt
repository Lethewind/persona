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
import androidx.compose.foundation.layout.width
import androidx.compose.foundation.shape.RoundedCornerShape
import androidx.compose.runtime.Composable
import androidx.compose.runtime.LaunchedEffect
import androidx.compose.runtime.getValue
import androidx.compose.runtime.mutableStateOf
import androidx.compose.runtime.saveable.rememberSaveable
import androidx.compose.runtime.setValue
import androidx.compose.ui.Alignment
import androidx.compose.ui.Modifier
import androidx.compose.ui.draw.clip
import androidx.compose.ui.res.pluralStringResource
import androidx.compose.ui.res.stringResource
import androidx.compose.ui.text.style.TextOverflow
import androidx.compose.ui.unit.dp
import com.pico.spatial.ui.design.PicoTheme
import com.pico.spatial.ui.design.Text
import com.pico.spatial.ui.design.TextField
import persona.spacepro.R
import persona.spacepro.state.PrimaryDestination
import persona.spacepro.state.SpatialCustomDeskPreset
import persona.spacepro.state.SpatialCustomPresetUpsertResult
import persona.spacepro.state.SpatialDeskPresetKind
import persona.spacepro.state.SpatialUiState
import persona.spacepro.state.SpatialWorkspacePrefs
import persona.spacepro.state.WorkspaceMode

/** Callbacks for applying and persisting built-in and custom user-named Spatial Desk workspace presets. */
data class DeskPresetsActions(
    val onApplyPreset: (SpatialDeskPresetKind, expectedHubGen: Long) -> Unit = { _, _ -> },
    val onSaveCurrentLayout: (expectedHubGen: Long) -> Unit = {},
    val onRestoreSavedLayout: (expectedHubGen: Long) -> Unit = {},
    val onClearSavedLayout: (expectedHubGen: Long) -> Unit = {},
    val onSaveCustomPreset: (
        name: String,
        allowOverwrite: Boolean,
        expectedHubGen: Long,
    ) -> SpatialCustomPresetUpsertResult = { _, _, _ -> SpatialCustomPresetUpsertResult.InvalidInput },
    val onApplyCustomPreset: (presetId: String, expectedHubGen: Long) -> Boolean = { _, _ -> false },
    val onDeleteCustomPreset: (presetId: String, expectedHubGen: Long) -> Boolean = { _, _ -> false },
)

/**
 * Collapsible secondary Settings form card (mirroring `SshTunnelSection`) for Spatial Desk Workspace Presets:
 * lets headset users switch between *Focus*, *Dual Review*, and *Multi-Agent Command* layouts, save/restore
 * their current workspace arrangement, or manage custom user-named desk presets per Persona server.
 */
@OptIn(ExperimentalLayoutApi::class)
@Composable
fun SpatialDeskPresetsSection(
    state: SpatialUiState,
    actions: DeskPresetsActions,
    modifier: Modifier = Modifier,
) {
    if (state.workspaceMode == WorkspaceMode.Unpaired) return
    val palette = LocalSpatialPalette.current
    val hubGen = state.machineTelemetry.hubGeneration
    var expanded by rememberSaveable { mutableStateOf(false) }
    var justSaved by rememberSaveable(hubGen) { mutableStateOf(false) }
    var customNameDraft by rememberSaveable(hubGen) { mutableStateOf("") }
    var pendingDeleteId by rememberSaveable(hubGen) { mutableStateOf<String?>(null) }
    var pendingOverwriteName by rememberSaveable(hubGen) { mutableStateOf<String?>(null) }
    var customNoticeRes by rememberSaveable(hubGen) { mutableStateOf<Int?>(null) }
    val restorable = SpatialWorkspacePrefs.resolveAvailable(
        snapshot = state.savedWorkspace,
        state = state,
        requireCompanionTarget = false,
    )
    val hasSavedSnapshot = state.savedWorkspace?.hasAnyPreference == true
    val activeCustomPreset = state.activeCustomDeskPresetId?.let { id ->
        state.customDeskPresets.firstOrNull { it.id == id }
    }
    val normalizedDraft = SpatialWorkspacePrefs.normalizePresetName(customNameDraft)
    val matchingPreset = if (normalizedDraft.isNotEmpty()) {
        state.customDeskPresets.firstOrNull { it.name.equals(normalizedDraft, ignoreCase = true) }
    } else {
        null
    }
    val atCapForNew = state.customDeskPresets.size >= SpatialWorkspacePrefs.MAX_CUSTOM_PRESETS && matchingPreset == null

    LaunchedEffect(expanded, hubGen, state.customDeskPresets) {
        if (!expanded || state.customDeskPresets.none { it.id == pendingDeleteId }) {
            pendingDeleteId = null
        }
        if (!expanded) {
            pendingOverwriteName = null
            customNoticeRes = null
        }
    }

    Column(
        modifier = modifier
            .fillMaxWidth()
            .readingSurface(fill = palette.readingInset, radius = SpatialTokens.ControlRadius)
            .padding(16.dp),
        verticalArrangement = Arrangement.spacedBy(12.dp),
    ) {
        Row(
            modifier = Modifier
                .fillMaxWidth()
                .clip(RoundedCornerShape(SpatialTokens.ControlRadius))
                .spatialCompactHitTarget()
                .spatialAdaptiveHover()
                .clickable {
                    expanded = !expanded
                    if (!expanded) {
                        pendingDeleteId = null
                        pendingOverwriteName = null
                        customNoticeRes = null
                    }
                }
                .padding(vertical = 4.dp),
            verticalAlignment = Alignment.CenterVertically,
            horizontalArrangement = Arrangement.spacedBy(10.dp),
        ) {
            Column(modifier = Modifier.weight(1f), verticalArrangement = Arrangement.spacedBy(2.dp)) {
                Text(
                    text = stringResource(R.string.spacepro_desk_presets_title),
                    style = spatialSubtitleStyle(),
                    color = PicoTheme.colorScheme.labelPrimary,
                    maxLines = 1,
                )
                Text(
                    text = activeCustomPreset?.name
                        ?: state.activeDeskPreset?.let { presetLabel(it) }
                        ?: stringResource(R.string.spacepro_desk_presets_subtitle),
                    style = spatialMetaStyle(),
                    color = PicoTheme.colorScheme.labelSecondary,
                    maxLines = 1,
                    overflow = TextOverflow.Ellipsis,
                )
            }
            Text(
                text = stringResource(
                    if (expanded) R.string.spacepro_desk_presets_collapse
                    else R.string.spacepro_desk_presets_expand,
                ),
                style = spatialMetaStyle(),
                color = palette.strongAccentInk,
                maxLines = 1,
            )
        }

        if (expanded) {
            Column(verticalArrangement = Arrangement.spacedBy(8.dp)) {
                SpatialDeskPresetKind.entries.forEach { preset ->
                    val isActive = state.activeDeskPreset == preset
                    val rowFill = if (isActive) palette.accentFill else palette.cardSurface
                    val titleInk = if (isActive) palette.onAccent else PicoTheme.colorScheme.labelPrimary
                    val subtitleInk = if (isActive) palette.onAccent.copy(alpha = 0.86f) else PicoTheme.colorScheme.labelSecondary
                    Row(
                        modifier = Modifier
                            .fillMaxWidth()
                            .clip(RoundedCornerShape(SpatialTokens.ControlRadius))
                            .background(rowFill)
                            .border(
                                width = 1.dp,
                                color = if (isActive) rowFill else palette.subtleBorder,
                                shape = RoundedCornerShape(SpatialTokens.ControlRadius),
                            )
                            .spatialCompactHitTarget()
                            .spatialAdaptiveHover()
                            .clickable {
                                justSaved = false
                                pendingDeleteId = null
                                pendingOverwriteName = null
                                customNoticeRes = null
                                actions.onApplyPreset(preset, hubGen)
                            }
                            .padding(horizontal = 14.dp, vertical = 10.dp),
                        verticalAlignment = Alignment.CenterVertically,
                        horizontalArrangement = Arrangement.spacedBy(10.dp),
                    ) {
                        Column(modifier = Modifier.weight(1f), verticalArrangement = Arrangement.spacedBy(2.dp)) {
                            Text(
                                text = presetLabel(preset),
                                style = spatialBodyStyle(),
                                color = titleInk,
                                maxLines = 1,
                            )
                            Text(
                                text = presetDescription(preset),
                                style = spatialMetaStyle(),
                                color = subtitleInk,
                                maxLines = 2,
                                overflow = TextOverflow.Ellipsis,
                            )
                        }
                        if (isActive) {
                            Text(
                                text = stringResource(R.string.spacepro_desk_preset_active),
                                style = spatialMetaStyle(),
                                color = palette.onAccent,
                                maxLines = 1,
                            )
                        }
                    }
                }
            }

            FlowRow(
                horizontalArrangement = Arrangement.spacedBy(8.dp),
                verticalArrangement = Arrangement.spacedBy(8.dp),
            ) {
                PresetActionPill(
                    label = stringResource(
                        if (justSaved) R.string.spacepro_desk_preset_saved_feedback
                        else R.string.spacepro_desk_preset_save_current,
                    ),
                    primary = true,
                    onClick = {
                        actions.onSaveCurrentLayout(hubGen)
                        justSaved = true
                    },
                )
                if (restorable != null) {
                    PresetActionPill(
                        label = stringResource(R.string.spacepro_desk_preset_restore_saved),
                        primary = false,
                        onClick = {
                            justSaved = false
                            actions.onRestoreSavedLayout(hubGen)
                        },
                    )
                }
                if (hasSavedSnapshot) {
                    PresetActionPill(
                        label = stringResource(R.string.spacepro_desk_preset_clear_saved),
                        primary = false,
                        danger = true,
                        onClick = {
                            justSaved = false
                            actions.onClearSavedLayout(hubGen)
                        },
                    )
                }
            }

            // Custom user-named presets per Persona server (up to MAX_CUSTOM_PRESETS).
            Column(
                modifier = Modifier
                    .fillMaxWidth()
                    .readingSurface(fill = palette.cardSurface, radius = SpatialTokens.ControlRadius)
                    .padding(14.dp),
                verticalArrangement = Arrangement.spacedBy(10.dp),
            ) {
                Row(
                    modifier = Modifier.fillMaxWidth(),
                    verticalAlignment = Alignment.CenterVertically,
                    horizontalArrangement = Arrangement.spacedBy(8.dp),
                ) {
                    Text(
                        text = stringResource(R.string.spacepro_desk_custom_presets_title),
                        style = spatialSubtitleStyle(),
                        color = PicoTheme.colorScheme.labelPrimary,
                        modifier = Modifier.weight(1f),
                        maxLines = 1,
                    )
                    Text(
                        text = stringResource(
                            R.string.spacepro_desk_custom_presets_count,
                            state.customDeskPresets.size,
                            SpatialWorkspacePrefs.MAX_CUSTOM_PRESETS,
                        ),
                        style = spatialMetaStyle(),
                        color = PicoTheme.colorScheme.labelSecondary,
                        maxLines = 1,
                    )
                }

                Row(
                    modifier = Modifier.fillMaxWidth(),
                    verticalAlignment = Alignment.CenterVertically,
                    horizontalArrangement = Arrangement.spacedBy(SpatialTokens.GapCozy),
                ) {
                    TextField(
                        value = customNameDraft,
                        onValueChange = { raw ->
                            customNameDraft = SpatialWorkspacePrefs.limitCodePoints(
                                raw = raw,
                                maxCodePoints = SpatialCustomDeskPreset.MAX_NAME_LENGTH,
                            )
                            pendingOverwriteName = null
                            customNoticeRes = null
                        },
                        singleLine = true,
                        placeholder = {
                            Text(
                                text = stringResource(R.string.spacepro_desk_custom_preset_name_placeholder),
                                style = spatialMetaStyle(),
                                color = palette.secondaryInk,
                                maxLines = 1,
                            )
                        },
                        modifier = Modifier
                            .weight(1f)
                            .defaultMinSize(minHeight = SpatialTokens.CompactHitMin),
                    )
                    PresetActionPill(
                        label = stringResource(R.string.spacepro_desk_custom_preset_save),
                        primary = true,
                        enabled = normalizedDraft.isNotEmpty() && !atCapForNew,
                        onClick = {
                            if (normalizedDraft.isNotEmpty() && !atCapForNew) {
                                when (val result = actions.onSaveCustomPreset(normalizedDraft, false, hubGen)) {
                                    is SpatialCustomPresetUpsertResult.Saved -> {
                                        customNameDraft = ""
                                        pendingDeleteId = null
                                        pendingOverwriteName = null
                                        customNoticeRes = null
                                        justSaved = false
                                    }
                                    is SpatialCustomPresetUpsertResult.DuplicateNameExists -> {
                                        pendingOverwriteName = result.existing.name
                                        pendingDeleteId = null
                                        customNoticeRes = null
                                    }
                                    SpatialCustomPresetUpsertResult.CapReached -> {
                                        pendingOverwriteName = null
                                        customNoticeRes = R.string.spacepro_desk_custom_preset_cap_hint
                                    }
                                    SpatialCustomPresetUpsertResult.InvalidInput -> {
                                        pendingOverwriteName = null
                                        customNoticeRes = R.string.spacepro_desk_custom_preset_save_failed
                                    }
                                }
                            }
                        },
                    )
                }

                if (pendingOverwriteName != null) {
                    Row(
                        modifier = Modifier
                            .fillMaxWidth()
                            .clip(RoundedCornerShape(SpatialTokens.ControlRadius))
                            .background(palette.cautionContainer)
                            .border(
                                width = 1.dp,
                                color = palette.cautionText.copy(alpha = 0.35f),
                                shape = RoundedCornerShape(SpatialTokens.ControlRadius),
                            )
                            .padding(horizontal = 14.dp, vertical = 10.dp),
                        verticalAlignment = Alignment.CenterVertically,
                        horizontalArrangement = Arrangement.spacedBy(10.dp),
                    ) {
                        Text(
                            text = stringResource(
                                R.string.spacepro_desk_custom_preset_replace_prompt,
                                pendingOverwriteName.orEmpty(),
                            ),
                            style = spatialMetaStyle(),
                            color = palette.cautionText,
                            modifier = Modifier.weight(1f),
                            maxLines = 2,
                            overflow = TextOverflow.Ellipsis,
                        )
                        PresetActionPill(
                            label = stringResource(R.string.spacepro_cancel),
                            primary = false,
                            onClick = { pendingOverwriteName = null },
                        )
                        Spacer(modifier = Modifier.width(SpatialTokens.DestructiveGap - 10.dp))
                        PresetActionPill(
                            label = stringResource(R.string.spacepro_desk_custom_preset_replace_confirm),
                            primary = true,
                            onClick = {
                                val result = actions.onSaveCustomPreset(normalizedDraft, true, hubGen)
                                if (result is SpatialCustomPresetUpsertResult.Saved) {
                                    customNameDraft = ""
                                    pendingOverwriteName = null
                                    pendingDeleteId = null
                                    customNoticeRes = null
                                    justSaved = false
                                } else {
                                    pendingOverwriteName = null
                                    customNoticeRes = R.string.spacepro_desk_custom_preset_save_failed
                                }
                            },
                        )
                    }
                } else if (atCapForNew || customNoticeRes == R.string.spacepro_desk_custom_preset_cap_hint) {
                    Text(
                        text = stringResource(
                            R.string.spacepro_desk_custom_preset_cap_hint,
                            SpatialWorkspacePrefs.MAX_CUSTOM_PRESETS,
                        ),
                        style = spatialMetaStyle(),
                        color = palette.cautionText,
                    )
                } else {
                    customNoticeRes?.let { noticeRes ->
                        Text(
                            text = stringResource(noticeRes),
                            style = spatialMetaStyle(),
                            color = palette.cautionText,
                        )
                    }
                }

                if (state.customDeskPresets.isEmpty()) {
                    Text(
                        text = stringResource(R.string.spacepro_desk_custom_presets_empty),
                        style = spatialMetaStyle(),
                        color = PicoTheme.colorScheme.labelSecondary,
                    )
                } else {
                    Column(verticalArrangement = Arrangement.spacedBy(8.dp)) {
                        state.customDeskPresets.forEach { custom ->
                            val isActive = state.activeCustomDeskPresetId == custom.id
                            val confirmingDelete = pendingDeleteId == custom.id
                            val rowFill = if (isActive) palette.accentFill else palette.readingInset
                            val rowTitleInk = if (isActive) palette.onAccent else PicoTheme.colorScheme.labelPrimary
                            val rowMetaInk = if (isActive) palette.onAccent.copy(alpha = 0.88f) else PicoTheme.colorScheme.labelSecondary
                            Row(
                                modifier = Modifier
                                    .fillMaxWidth()
                                    .clip(RoundedCornerShape(SpatialTokens.ControlRadius))
                                    .background(rowFill)
                                    .border(
                                        width = 1.dp,
                                        color = if (isActive) rowFill else palette.subtleBorder,
                                        shape = RoundedCornerShape(SpatialTokens.ControlRadius),
                                    )
                                    .padding(horizontal = 14.dp, vertical = 10.dp),
                                verticalAlignment = Alignment.CenterVertically,
                                horizontalArrangement = Arrangement.spacedBy(10.dp),
                            ) {
                                Column(
                                    modifier = Modifier
                                        .weight(1f)
                                        .clip(RoundedCornerShape(SpatialTokens.ControlRadius))
                                        .spatialCompactHitTarget()
                                        .spatialAdaptiveHover()
                                        .clickable {
                                            pendingDeleteId = null
                                            pendingOverwriteName = null
                                            justSaved = false
                                            val applied = actions.onApplyCustomPreset(custom.id, hubGen)
                                            customNoticeRes = if (applied) null else R.string.spacepro_desk_custom_preset_apply_failed
                                        }
                                        .padding(vertical = 2.dp),
                                    verticalArrangement = Arrangement.spacedBy(2.dp),
                                ) {
                                    Text(
                                        text = custom.name,
                                        style = spatialBodyStyle(),
                                        color = rowTitleInk,
                                        maxLines = 1,
                                        overflow = TextOverflow.Ellipsis,
                                    )
                                    Text(
                                        text = customPresetSummary(custom),
                                        style = spatialMetaStyle(),
                                        color = rowMetaInk,
                                        maxLines = 1,
                                        overflow = TextOverflow.Ellipsis,
                                    )
                                }
                                if (confirmingDelete) {
                                    PresetActionPill(
                                        label = stringResource(R.string.spacepro_cancel),
                                        primary = false,
                                        onAccentSurface = isActive,
                                        onClick = { pendingDeleteId = null },
                                    )
                                    Spacer(modifier = Modifier.width(SpatialTokens.DestructiveGap - 10.dp))
                                    PresetActionPill(
                                        label = stringResource(R.string.spacepro_desk_custom_preset_confirm_delete),
                                        primary = false,
                                        dangerStrong = true,
                                        onClick = {
                                            pendingDeleteId = null
                                            pendingOverwriteName = null
                                            val deleted = actions.onDeleteCustomPreset(custom.id, hubGen)
                                            if (deleted) customNoticeRes = null
                                        },
                                    )
                                } else {
                                    if (isActive) {
                                        Text(
                                            text = stringResource(R.string.spacepro_desk_preset_active),
                                            style = spatialMetaStyle(),
                                            color = palette.onAccent,
                                            maxLines = 1,
                                        )
                                    } else {
                                        PresetActionPill(
                                            label = stringResource(R.string.spacepro_desk_custom_preset_apply),
                                            primary = false,
                                            onClick = {
                                                pendingDeleteId = null
                                                pendingOverwriteName = null
                                                justSaved = false
                                                val applied = actions.onApplyCustomPreset(custom.id, hubGen)
                                                customNoticeRes = if (applied) null else R.string.spacepro_desk_custom_preset_apply_failed
                                            },
                                        )
                                    }
                                    Spacer(modifier = Modifier.width(SpatialTokens.GapCozy))
                                    PresetActionPill(
                                        label = stringResource(R.string.spacepro_desk_custom_preset_delete),
                                        primary = false,
                                        danger = !isActive,
                                        onAccentSurface = isActive,
                                        onClick = {
                                            pendingDeleteId = custom.id
                                            pendingOverwriteName = null
                                        },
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

@Composable
private fun customPresetSummary(preset: SpatialCustomDeskPreset): String {
    val snap = preset.snapshot
    val dest = when (snap.primaryDestination) {
        PrimaryDestination.Agents -> stringResource(R.string.spacepro_nav_agents)
        PrimaryDestination.Assistant, null -> stringResource(R.string.spacepro_nav_assistant)
    }
    val companions = snap.normalizedDetachedKeys.size +
        (if (!snap.remoteScreenMachineId.isNullOrBlank()) 1 else 0) +
        (if (snap.overviewOpen) 1 else 0)
    return if (companions > 0) {
        pluralStringResource(R.plurals.spacepro_desk_custom_preset_summary_windows, companions, dest, companions)
    } else {
        dest
    }
}

@Composable
private fun PresetActionPill(
    label: String,
    primary: Boolean,
    danger: Boolean = false,
    dangerStrong: Boolean = false,
    onAccentSurface: Boolean = false,
    enabled: Boolean = true,
    onClick: () -> Unit,
) {
    val palette = LocalSpatialPalette.current
    val fill = when {
        !enabled -> palette.controlFill
        dangerStrong -> palette.dangerAccent
        onAccentSurface -> palette.onAccent.copy(alpha = 0.20f)
        primary -> palette.accentFill
        danger -> palette.dangerContainer
        else -> palette.controlFill
    }
    val ink = when {
        !enabled -> palette.tertiaryInk
        dangerStrong -> palette.onDangerAccent
        onAccentSurface -> palette.onAccent
        primary -> palette.onAccent
        danger -> palette.dangerAccent
        else -> palette.primaryInk
    }
    val borderColor = when {
        !enabled -> palette.subtleBorder
        dangerStrong -> palette.dangerAccent
        onAccentSurface -> palette.onAccent.copy(alpha = 0.40f)
        danger -> palette.dangerAccent.copy(alpha = 0.45f)
        primary -> palette.accentFill
        else -> palette.subtleBorder
    }
    Box(
        modifier = Modifier
            .clip(RoundedCornerShape(SpatialTokens.PillRadius))
            .background(fill)
            .border(
                width = 1.dp,
                color = borderColor,
                shape = RoundedCornerShape(SpatialTokens.PillRadius),
            )
            .spatialCompactHitTarget()
            .then(if (enabled) Modifier.spatialAdaptiveHover(SpatialTokens.PillRadius) else Modifier)
            .clickable(enabled = enabled, onClick = onClick)
            .padding(horizontal = 14.dp, vertical = 8.dp),
        contentAlignment = Alignment.Center,
    ) {
        Text(text = label, style = spatialMetaStyle(), color = ink, maxLines = 1)
    }
}

@Composable
internal fun presetLabel(preset: SpatialDeskPresetKind): String = when (preset) {
    SpatialDeskPresetKind.Focus -> stringResource(R.string.spacepro_desk_preset_focus)
    SpatialDeskPresetKind.DualReview -> stringResource(R.string.spacepro_desk_preset_dual_review)
    SpatialDeskPresetKind.MultiAgentCommand -> stringResource(R.string.spacepro_desk_preset_multi_agent)
}

@Composable
private fun presetDescription(preset: SpatialDeskPresetKind): String = when (preset) {
    SpatialDeskPresetKind.Focus -> stringResource(R.string.spacepro_desk_preset_focus_desc)
    SpatialDeskPresetKind.DualReview -> stringResource(R.string.spacepro_desk_preset_dual_review_desc)
    SpatialDeskPresetKind.MultiAgentCommand -> stringResource(R.string.spacepro_desk_preset_multi_agent_desc)
}
