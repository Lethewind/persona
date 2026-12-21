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
import androidx.compose.foundation.layout.PaddingValues
import androidx.compose.foundation.layout.Row
import androidx.compose.foundation.layout.Spacer
import androidx.compose.foundation.layout.defaultMinSize
import androidx.compose.foundation.layout.fillMaxWidth
import androidx.compose.foundation.layout.padding
import androidx.compose.foundation.layout.width
import androidx.compose.foundation.lazy.LazyColumn
import androidx.compose.foundation.lazy.items
import androidx.compose.foundation.rememberScrollState
import androidx.compose.foundation.shape.RoundedCornerShape
import androidx.compose.foundation.text.BasicTextField
import androidx.compose.runtime.Composable
import androidx.compose.runtime.Immutable
import androidx.compose.runtime.LaunchedEffect
import androidx.compose.runtime.getValue
import androidx.compose.runtime.mutableIntStateOf
import androidx.compose.runtime.mutableStateMapOf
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
import persona.core.contracts.api.MemoryFile
import persona.core.contracts.api.SavedPlace
import persona.core.contracts.api.SpaceMd
import persona.core.contracts.api.SpaceMdError
import persona.core.contracts.api.SpaceMdPart
import persona.core.contracts.api.SpaceMdText
import persona.core.contracts.api.Track
import persona.core.contracts.api.Tracks
import persona.core.contracts.generated.MemoryDreamPhase
import persona.core.contracts.generated.MemoryDreamRun
import persona.core.contracts.generated.MemoryDreamStatus
import persona.core.contracts.generated.MemoryDreamUndo
import persona.spacepro.R
import persona.spacepro.state.SpatialAssistantMemoryErrorKind
import persona.spacepro.state.SpatialAssistantMemoryModel
import persona.spacepro.state.SpatialAssistantMemoryNoticeKind
import persona.spacepro.state.SpatialAssistantMemoryState
import persona.spacepro.state.SpatialKnowledgeSection
import java.util.Locale

@Immutable
data class AssistantMemoryActions(
    val onSelectSection: (SpatialKnowledgeSection) -> Unit = {},
    val onRefresh: () -> Unit = {},
    val onDismissFeedback: () -> Unit = {},
    val onSaveNotes: (String) -> Unit = {},
    val onSaveMemoryFile: (name: String, content: String, isUpdate: Boolean) -> Unit = { _, _, _ -> },
    val onEditMemoryCard: (name: String, revision: String, title: String?, category: String?, body: String?) -> Unit = { _, _, _, _, _ -> },
    val onDeleteMemoryFile: (name: String) -> Unit = {},
    val onUndoMemoryDream: (runId: String) -> Unit = {},
    val onSavePlace: (id: String, name: String, address: String, latText: String, lonText: String, radiusMeters: Int) -> Unit = { _, _, _, _, _, _ -> },
    val onDeletePlace: (id: String) -> Unit = {},
    val onSelectTrack: (slug: String) -> Unit = {},
    val onReloadSpaceMd: (slug: String) -> Unit = {},
    val onCreateTrack: (title: String, rawSlug: String, kind: String, description: String, categories: List<String>) -> Unit = { _, _, _, _, _ -> },
    val onUpdateTrack: (slug: String, revision: Long, title: String, description: String, categories: List<String>) -> Unit = { _, _, _, _, _ -> },
    val onToggleArchiveTrack: (slug: String, revision: Long, archived: Boolean) -> Unit = { _, _, _ -> },
    val onSaveSpaceMd: (slug: String, baseDigest: String, originalContent: String, humanEdits: Map<Int, String>) -> Unit = { _, _, _, _ -> },
)

private enum class MemoryPillTone {
    Primary,
    Neutral,
    Selected,
    DangerSubtle,
    DangerSolid,
}

/**
 * Direct Cloud Crystal glass pill button guaranteeing WCAG AAA contrast in BOTH Authentic Light
 * and Dark modes (avoiding PICO `Button`'s milky wash on primary or first-in-tab controls).
 */
@Composable
private fun MemoryActionPill(
    label: String,
    onClick: () -> Unit,
    modifier: Modifier = Modifier,
    enabled: Boolean = true,
    tone: MemoryPillTone = MemoryPillTone.Neutral,
    isSelected: Boolean? = null,
    compact: Boolean = false,
) {
    val palette = LocalSpatialPalette.current
    val selectedStateDesc = stringResource(R.string.spacepro_state_selected)
    val containerColor = if (!enabled) {
        palette.readingInset
    } else {
        when (tone) {
            MemoryPillTone.Primary -> palette.accentFill
            MemoryPillTone.Neutral -> palette.controlFill
            MemoryPillTone.Selected -> palette.selectedSurface
            MemoryPillTone.DangerSubtle -> palette.dangerContainer
            MemoryPillTone.DangerSolid -> palette.dangerAccent
        }
    }
    val borderColor = if (!enabled) {
        palette.subtleBorder
    } else {
        when (tone) {
            MemoryPillTone.Primary -> palette.accent
            MemoryPillTone.Neutral -> palette.subtleBorder
            MemoryPillTone.Selected -> palette.accent
            MemoryPillTone.DangerSubtle -> palette.dangerAccent.copy(alpha = if (palette.isDark) 0.55f else 0.35f)
            MemoryPillTone.DangerSolid -> palette.dangerAccent
        }
    }
    val contentColor = if (!enabled) {
        palette.secondaryInk
    } else {
        when (tone) {
            MemoryPillTone.Primary -> palette.onAccent
            MemoryPillTone.Neutral -> palette.primaryInk
            MemoryPillTone.Selected -> palette.strongAccentInk
            MemoryPillTone.DangerSubtle -> if (palette.isDark) Color(0xFFFFB4AE) else palette.dangerAccent
            MemoryPillTone.DangerSolid -> palette.onDangerAccent
        }
    }
    val minHeight = if (compact) SpatialTokens.CompactHitMin else SpatialTokens.HitMin
    val selectionMod = if (isSelected != null) {
        Modifier.semantics {
            selected = isSelected
            if (isSelected) stateDescription = selectedStateDesc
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
            .then(selectionMod)
            .clickable(enabled = enabled, role = Role.Button, onClick = onClick)
            .padding(horizontal = if (compact) 14.dp else 16.dp, vertical = if (compact) 8.dp else 10.dp),
        contentAlignment = Alignment.Center,
    ) {
        Text(
            text = label,
            style = spatialMetaStyle().copy(
                fontWeight = if (tone == MemoryPillTone.Primary || tone == MemoryPillTone.Selected) {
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
internal fun KnowledgeSectionSwitcherRow(
    activeSection: SpatialKnowledgeSection,
    onSelectSection: (SpatialKnowledgeSection) -> Unit,
    modifier: Modifier = Modifier,
) {
    Row(
        modifier = modifier
            .fillMaxWidth()
            .horizontalScroll(rememberScrollState()),
        horizontalArrangement = Arrangement.spacedBy(SpatialTokens.GapCozy),
        verticalAlignment = Alignment.CenterVertically,
    ) {
        SpatialKnowledgeSection.entries.forEach { section ->
            val selected = activeSection == section
            val labelRes = when (section) {
                SpatialKnowledgeSection.KnowledgeBase -> R.string.spacepro_memory_tab_kb
                SpatialKnowledgeSection.NotesAndMemory -> R.string.spacepro_memory_tab_notes
                SpatialKnowledgeSection.Places -> R.string.spacepro_memory_tab_places
                SpatialKnowledgeSection.Spaces -> R.string.spacepro_memory_tab_spaces
            }
            MemoryActionPill(
                label = stringResource(labelRes),
                onClick = { onSelectSection(section) },
                tone = if (selected) MemoryPillTone.Primary else MemoryPillTone.Neutral,
                isSelected = selected,
                compact = true,
            )
        }
    }
}

@Composable
internal fun SpatialAssistantMemoryPane(
    memoryState: SpatialAssistantMemoryState,
    badge: String?,
    canOpenWeb: Boolean,
    actions: AssistantMemoryActions,
    onOpenWebView: () -> Unit,
    modifier: Modifier = Modifier,
) {
    val hubGen = memoryState.hubGeneration
    val controlsBusy = memoryState.busy || memoryState.loading

    LaunchedEffect(hubGen, memoryState.activeSection) {
        if (!memoryState.loaded && !memoryState.loading) {
            actions.onRefresh()
        }
    }

    Column(
        modifier = modifier,
        verticalArrangement = Arrangement.spacedBy(SpatialTokens.GapMin),
    ) {
        WorkbenchActionToolbar(
            badge = badge,
            loading = memoryState.loading || memoryState.busy || memoryState.spaceMdLoading,
            canOpenWeb = canOpenWeb,
            onRefresh = actions.onRefresh,
            onOpenWebView = onOpenWebView,
        ) {
            val subtitleRes = when (memoryState.activeSection) {
                SpatialKnowledgeSection.KnowledgeBase -> R.string.spacepro_memory_tab_kb
                SpatialKnowledgeSection.NotesAndMemory -> R.string.spacepro_memory_tab_notes
                SpatialKnowledgeSection.Places -> R.string.spacepro_memory_places_title
                SpatialKnowledgeSection.Spaces -> R.string.spacepro_memory_spaces_title
            }
            Text(
                text = stringResource(subtitleRes),
                style = spatialSubtitleStyle(),
                color = PicoTheme.colorScheme.labelPrimary,
                maxLines = 1,
                overflow = TextOverflow.Ellipsis,
            )
        }

        if (memoryState.feedbackKind != null || memoryState.feedbackErrorKind != null) {
            AssistantMemoryFeedbackBanner(
                notice = memoryState.feedbackKind,
                error = memoryState.feedbackErrorKind,
                detail = memoryState.feedbackDetail,
                onDismiss = actions.onDismissFeedback,
            )
        }

        if (memoryState.loading && !memoryState.loaded) {
            WorkbenchEmptyCard(message = stringResource(R.string.spacepro_memory_loading))
            return
        }

        when (memoryState.activeSection) {
            SpatialKnowledgeSection.NotesAndMemory -> NotesAndMemorySectionBody(
                hubGen = hubGen,
                memoryState = memoryState,
                controlsBusy = controlsBusy,
                actions = actions,
                modifier = Modifier.weight(1f).fillMaxWidth(),
            )
            SpatialKnowledgeSection.Places -> PlacesSectionBody(
                hubGen = hubGen,
                memoryState = memoryState,
                controlsBusy = controlsBusy,
                actions = actions,
                modifier = Modifier.weight(1f).fillMaxWidth(),
            )
            SpatialKnowledgeSection.Spaces -> SpacesSectionBody(
                hubGen = hubGen,
                memoryState = memoryState,
                controlsBusy = controlsBusy,
                actions = actions,
                modifier = Modifier.weight(1f).fillMaxWidth(),
            )
            SpatialKnowledgeSection.KnowledgeBase -> Unit
        }
    }
}

@Composable
private fun AssistantMemoryFeedbackBanner(
    notice: SpatialAssistantMemoryNoticeKind?,
    error: SpatialAssistantMemoryErrorKind?,
    detail: String?,
    onDismiss: () -> Unit,
) {
    val palette = LocalSpatialPalette.current
    val isError = error != null
    val headline = when {
        error != null -> when (error) {
            SpatialAssistantMemoryErrorKind.InvalidMemoryName -> stringResource(R.string.spacepro_memory_err_invalid_name)
            SpatialAssistantMemoryErrorKind.DuplicateMemoryName -> stringResource(R.string.spacepro_memory_err_duplicate_name)
            SpatialAssistantMemoryErrorKind.InvalidPlace -> stringResource(R.string.spacepro_memory_err_invalid_place)
            SpatialAssistantMemoryErrorKind.InvalidSpaceTitle -> stringResource(R.string.spacepro_memory_err_invalid_space_title)
            SpatialAssistantMemoryErrorKind.InvalidSpaceSlug -> stringResource(R.string.spacepro_memory_err_invalid_space_slug)
            SpatialAssistantMemoryErrorKind.DuplicateSpaceSlug -> stringResource(R.string.spacepro_memory_err_duplicate_space_slug)
            SpatialAssistantMemoryErrorKind.ManagedBlockChanged -> stringResource(R.string.spacepro_memory_err_managed_block)
            SpatialAssistantMemoryErrorKind.SpaceMdConflict -> stringResource(R.string.spacepro_memory_err_spacemd_conflict)
            SpatialAssistantMemoryErrorKind.SpaceMdOffline -> stringResource(R.string.spacepro_memory_err_spacemd_offline)
            SpatialAssistantMemoryErrorKind.SpaceMdMissing -> stringResource(R.string.spacepro_memory_err_spacemd_missing)
            SpatialAssistantMemoryErrorKind.RevisionConflict -> stringResource(R.string.spacepro_memory_err_revision_conflict)
            SpatialAssistantMemoryErrorKind.NotFound -> stringResource(R.string.spacepro_memory_err_not_found)
            SpatialAssistantMemoryErrorKind.Forbidden -> stringResource(R.string.spacepro_memory_err_forbidden)
            SpatialAssistantMemoryErrorKind.Unsupported -> stringResource(R.string.spacepro_memory_err_unsupported)
            SpatialAssistantMemoryErrorKind.Failed -> stringResource(R.string.spacepro_memory_err_failed)
        }
        notice != null -> when (notice) {
            SpatialAssistantMemoryNoticeKind.NotesSaved -> stringResource(R.string.spacepro_memory_notice_notes_saved)
            SpatialAssistantMemoryNoticeKind.MemoryCreated -> stringResource(R.string.spacepro_memory_notice_memory_created)
            SpatialAssistantMemoryNoticeKind.MemoryUpdated -> stringResource(R.string.spacepro_memory_notice_memory_saved)
            SpatialAssistantMemoryNoticeKind.MemoryDeleted -> stringResource(R.string.spacepro_memory_notice_memory_deleted)
            SpatialAssistantMemoryNoticeKind.DreamUndone -> stringResource(R.string.spacepro_memory_notice_dream_undone)
            SpatialAssistantMemoryNoticeKind.PlaceCreated -> stringResource(R.string.spacepro_memory_notice_place_created)
            SpatialAssistantMemoryNoticeKind.PlaceUpdated -> stringResource(R.string.spacepro_memory_notice_place_saved)
            SpatialAssistantMemoryNoticeKind.PlaceDeleted -> stringResource(R.string.spacepro_memory_notice_place_deleted)
            SpatialAssistantMemoryNoticeKind.SpaceCreated -> stringResource(R.string.spacepro_memory_notice_space_created)
            SpatialAssistantMemoryNoticeKind.SpaceUpdated -> stringResource(R.string.spacepro_memory_notice_space_updated)
            SpatialAssistantMemoryNoticeKind.SpaceArchived -> stringResource(R.string.spacepro_memory_notice_space_archived)
            SpatialAssistantMemoryNoticeKind.SpaceRestored -> stringResource(R.string.spacepro_memory_notice_space_restored)
            SpatialAssistantMemoryNoticeKind.SpaceMdSaved -> stringResource(R.string.spacepro_memory_notice_spacemd_saved)
        }
        else -> return
    }
    val fill = if (isError) palette.dangerContainer else palette.readingInset
    val borderColor = if (isError) palette.dangerAccent.copy(alpha = 0.45f) else palette.subtleBorder
    val titleColor = if (isError) {
        if (palette.isDark) Color(0xFFFFB4AE) else palette.dangerAccent
    } else {
        palette.positiveText
    }
    Row(
        modifier = Modifier
            .fillMaxWidth()
            .readingSurface(fill = fill)
            .border(1.dp, borderColor, RoundedCornerShape(SpatialTokens.CardRadius))
            .padding(horizontal = 16.dp, vertical = 12.dp),
        verticalAlignment = Alignment.CenterVertically,
        horizontalArrangement = Arrangement.spacedBy(SpatialTokens.GapCozy),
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
        MemoryActionPill(
            label = stringResource(R.string.spacepro_close),
            onClick = onDismiss,
            compact = true,
        )
    }
}

@Composable
private fun MemoryInlineTextField(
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
            .defaultMinSize(minHeight = if (singleLine) SpatialTokens.CompactHitMin else 92.dp)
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
private fun MemoryBadgePill(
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
private fun MemoryDestructiveConfirmRow(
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
            MemoryActionPill(
                label = stringResource(R.string.spacepro_memory_cancel),
                onClick = onCancel,
                enabled = !busy,
                tone = MemoryPillTone.Neutral,
                compact = true,
            )
            MemoryActionPill(
                label = confirmLabel,
                onClick = onConfirm,
                enabled = !busy,
                tone = MemoryPillTone.DangerSolid,
                compact = true,
            )
        }
    }
}

@Composable
private fun NotesAndMemorySectionBody(
    hubGen: Long,
    memoryState: SpatialAssistantMemoryState,
    controlsBusy: Boolean,
    actions: AssistantMemoryActions,
    modifier: Modifier = Modifier,
) {
    val palette = LocalSpatialPalette.current
    val serverNotes = memoryState.notes.notes ?: memoryState.notes.effective
    var draftManager by remember(hubGen) { mutableStateOf(memoryState.loadedManager) }
    var notesDraft by remember(hubGen) { mutableStateOf(serverNotes) }
    var lastSyncedNotes by remember(hubGen) { mutableStateOf(serverNotes) }

    var editingFileName by remember(hubGen) { mutableStateOf<String?>(null) }
    var editTitleDraft by remember(hubGen) { mutableStateOf("") }
    var editCategoryDraft by remember(hubGen) { mutableStateOf("") }
    var editBodyDraft by remember(hubGen) { mutableStateOf("") }
    var confirmingDeleteFile by remember(hubGen) { mutableStateOf<String?>(null) }
    var confirmingUndoDreamId by remember(hubGen) { mutableStateOf<String?>(null) }

    var newFileName by remember(hubGen) { mutableStateOf("") }
    var newFileContent by remember(hubGen) { mutableStateOf("") }

    val hasUnsavedNotesOrMemoryDraft = notesDraft != lastSyncedNotes ||
        editingFileName != null ||
        newFileName.isNotBlank() ||
        newFileContent.isNotBlank()
    val managerMismatched = draftManager != memoryState.loadedManager

    LaunchedEffect(memoryState.loadedManager, serverNotes) {
        if (memoryState.loadedManager == draftManager) {
            if (notesDraft == lastSyncedNotes) {
                notesDraft = serverNotes
            }
            lastSyncedNotes = serverNotes
        } else if (!hasUnsavedNotesOrMemoryDraft) {
            draftManager = memoryState.loadedManager
            notesDraft = serverNotes
            lastSyncedNotes = serverNotes
            confirmingDeleteFile = null
            confirmingUndoDreamId = null
        }
    }

    LaunchedEffect(memoryState.feedbackNonce, memoryState.feedbackKind) {
        when (memoryState.feedbackKind) {
            SpatialAssistantMemoryNoticeKind.NotesSaved -> {
                if (!managerMismatched) {
                    notesDraft = serverNotes
                    lastSyncedNotes = serverNotes
                }
            }
            SpatialAssistantMemoryNoticeKind.MemoryCreated -> {
                newFileName = ""
                newFileContent = ""
            }
            SpatialAssistantMemoryNoticeKind.MemoryUpdated -> {
                editingFileName = null
            }
            else -> Unit
        }
    }

    LaunchedEffect(memoryState.memoryFiles, managerMismatched) {
        if (!managerMismatched) {
            val names = memoryState.memoryFiles.mapTo(HashSet()) { it.name }
            if (editingFileName != null && editingFileName !in names) editingFileName = null
            if (confirmingDeleteFile != null && confirmingDeleteFile !in names) confirmingDeleteFile = null
        }
    }

    val dreamRuns = remember(memoryState.memoryDreams) {
        SpatialAssistantMemoryModel.recentDreamRuns(memoryState.memoryDreams)
    }
    LaunchedEffect(dreamRuns) {
        val ids = dreamRuns.mapTo(HashSet()) { it.id.raw }
        if (confirmingUndoDreamId != null && confirmingUndoDreamId !in ids) {
            confirmingUndoDreamId = null
        }
    }

    LazyColumn(
        modifier = modifier,
        verticalArrangement = Arrangement.spacedBy(SpatialTokens.GapCozy),
        contentPadding = PaddingValues(bottom = 72.dp),
    ) {
        if (managerMismatched) {
            item(key = "notes_manager_mismatch") {
                ManagerDraftMismatchBanner(
                    controlsBusy = controlsBusy,
                    onDiscardAndAdopt = {
                        draftManager = memoryState.loadedManager
                        notesDraft = serverNotes
                        lastSyncedNotes = serverNotes
                        editingFileName = null
                        newFileName = ""
                        newFileContent = ""
                        confirmingDeleteFile = null
                        confirmingUndoDreamId = null
                    },
                )
            }
        }

        item(key = "notes_card") {
            Column(
                modifier = Modifier
                    .fillMaxWidth()
                    .readingSurface(fill = palette.readingInset)
                    .border(1.dp, palette.subtleBorder, RoundedCornerShape(SpatialTokens.CardRadius))
                    .padding(horizontal = 20.dp, vertical = 16.dp),
                verticalArrangement = Arrangement.spacedBy(10.dp),
            ) {
                val notesDirty = notesDraft != lastSyncedNotes
                Row(
                    modifier = Modifier.fillMaxWidth(),
                    verticalAlignment = Alignment.CenterVertically,
                    horizontalArrangement = Arrangement.spacedBy(10.dp),
                ) {
                    Text(
                        text = stringResource(R.string.spacepro_memory_notes_title),
                        style = spatialSubtitleStyle(),
                        color = PicoTheme.colorScheme.labelPrimary,
                        modifier = Modifier.weight(1f),
                    )
                    if (notesDirty) {
                        MemoryBadgePill(
                            text = stringResource(R.string.spacepro_memory_unsaved_badge),
                            containerColor = palette.selectedSurface,
                            contentColor = palette.strongAccentInk,
                        )
                    }
                }
                Text(
                    text = stringResource(R.string.spacepro_memory_notes_hint),
                    style = spatialMetaStyle(),
                    color = PicoTheme.colorScheme.labelSecondary,
                )
                if (!memoryState.notesSupported) {
                    Text(
                        text = stringResource(R.string.spacepro_memory_unsupported),
                        style = spatialMetaStyle(),
                        color = PicoTheme.colorScheme.labelTertiary,
                    )
                } else {
                    MemoryInlineTextField(
                        value = notesDraft,
                        onValueChange = { notesDraft = it },
                        placeholder = stringResource(R.string.spacepro_memory_notes_placeholder),
                        enabled = !controlsBusy,
                        singleLine = false,
                        minLines = 3,
                    )
                    Row(
                        horizontalArrangement = Arrangement.spacedBy(10.dp),
                        verticalAlignment = Alignment.CenterVertically,
                    ) {
                        MemoryActionPill(
                            label = stringResource(R.string.spacepro_memory_notes_save),
                            onClick = { actions.onSaveNotes(notesDraft) },
                            enabled = !controlsBusy && !managerMismatched && notesDirty,
                            tone = MemoryPillTone.Primary,
                        )
                        if (notesDirty) {
                            MemoryActionPill(
                                label = stringResource(R.string.spacepro_memory_reset),
                                onClick = { notesDraft = lastSyncedNotes },
                                enabled = !controlsBusy,
                                tone = MemoryPillTone.Neutral,
                            )
                        }
                    }
                }
            }
        }

        item(key = "memory_files_header") {
            Text(
                text = stringResource(R.string.spacepro_memory_files_title),
                style = spatialSubtitleStyle(),
                color = PicoTheme.colorScheme.labelPrimary,
                modifier = Modifier.padding(top = 4.dp),
            )
        }

        if (!memoryState.memorySupported) {
            item(key = "memory_unsupported") {
                WorkbenchEmptyCard(message = stringResource(R.string.spacepro_memory_unsupported))
            }
        } else if (memoryState.memoryFiles.isEmpty()) {
            item(key = "memory_empty") {
                WorkbenchEmptyCard(message = stringResource(R.string.spacepro_memory_files_empty))
            }
        } else {
            items(memoryState.memoryFiles, key = { "mem:${it.name}" }) { file ->
                MemoryFileCardRow(
                    file = file,
                    isEditing = editingFileName == file.name,
                    isConfirmingDelete = confirmingDeleteFile == file.name,
                    editTitle = if (editingFileName == file.name) editTitleDraft else "",
                    editCategory = if (editingFileName == file.name) editCategoryDraft else "",
                    editBody = if (editingFileName == file.name) editBodyDraft else "",
                    controlsBusy = controlsBusy || managerMismatched,
                    onStartEdit = {
                        if (!SpatialAssistantMemoryModel.isMemoryFileEditable(file)) return@MemoryFileCardRow
                        confirmingDeleteFile = null
                        editingFileName = file.name
                        editTitleDraft = file.card?.title ?: file.name
                        editCategoryDraft = file.card?.category.orEmpty()
                        editBodyDraft = file.card?.body ?: file.content
                    },
                    onEditTitleChange = { editTitleDraft = it },
                    onEditCategoryChange = { editCategoryDraft = it },
                    onEditBodyChange = { editBodyDraft = it },
                    onSaveEdit = {
                        val card = file.card
                        val rev = card?.revision?.trim().orEmpty()
                        if (card != null && rev.isNotEmpty()) {
                            actions.onEditMemoryCard(
                                file.name,
                                rev,
                                editTitleDraft,
                                editCategoryDraft,
                                editBodyDraft,
                            )
                        } else if (card == null) {
                            actions.onSaveMemoryFile(file.name, editBodyDraft, true)
                        }
                    },
                    onCancelEdit = { editingFileName = null },
                    onRequestDelete = {
                        editingFileName = null
                        confirmingDeleteFile = file.name
                    },
                    onConfirmDelete = {
                        confirmingDeleteFile = null
                        actions.onDeleteMemoryFile(file.name)
                    },
                    onCancelDelete = { confirmingDeleteFile = null },
                )
            }
        }

        if (memoryState.memorySupported) {
            item(key = "memory_create_card") {
                Column(
                    modifier = Modifier
                        .fillMaxWidth()
                        .readingSurface(fill = palette.readingInset)
                        .border(1.dp, palette.subtleBorder, RoundedCornerShape(SpatialTokens.CardRadius))
                        .padding(horizontal = 20.dp, vertical = 16.dp),
                    verticalArrangement = Arrangement.spacedBy(10.dp),
                ) {
                    Text(
                        text = stringResource(R.string.spacepro_memory_file_new_title),
                        style = spatialSubtitleStyle(),
                        color = PicoTheme.colorScheme.labelPrimary,
                    )
                    MemoryInlineTextField(
                        value = newFileName,
                        onValueChange = { newFileName = it },
                        placeholder = stringResource(R.string.spacepro_memory_file_name_placeholder),
                        enabled = !controlsBusy,
                        singleLine = true,
                    )
                    MemoryInlineTextField(
                        value = newFileContent,
                        onValueChange = { newFileContent = it },
                        placeholder = stringResource(R.string.spacepro_memory_file_content_placeholder),
                        enabled = !controlsBusy,
                        singleLine = false,
                        minLines = 3,
                    )
                    val normalizedNewName = SpatialAssistantMemoryModel.normalizeMemoryFileName(newFileName)
                    val isDuplicateNewName = normalizedNewName != null &&
                        SpatialAssistantMemoryModel.hasExistingMemoryFile(normalizedNewName, memoryState.memoryFiles)
                    if (isDuplicateNewName) {
                        Text(
                            text = stringResource(R.string.spacepro_memory_err_duplicate_name),
                            style = spatialMetaStyle(),
                            color = if (palette.isDark) Color(0xFFFFB4AE) else palette.dangerAccent,
                        )
                    }
                    val canCreate = !controlsBusy &&
                        !managerMismatched &&
                        normalizedNewName != null &&
                        !isDuplicateNewName &&
                        newFileContent.trim().isNotEmpty()
                    MemoryActionPill(
                        label = stringResource(R.string.spacepro_memory_file_create_cta),
                        onClick = { actions.onSaveMemoryFile(newFileName, newFileContent, false) },
                        enabled = canCreate,
                        tone = MemoryPillTone.Primary,
                    )
                }
            }
        }

        val dreams = memoryState.memoryDreams
        if (dreams != null) {
            item(key = "memory_dreams_card") {
                MemoryDreamsCard(
                    status = dreams,
                    runs = dreamRuns,
                    confirmingUndoId = confirmingUndoDreamId,
                    controlsBusy = controlsBusy,
                    onRequestUndo = { confirmingUndoDreamId = it },
                    onConfirmUndo = { id ->
                        confirmingUndoDreamId = null
                        actions.onUndoMemoryDream(id)
                    },
                    onCancelUndo = { confirmingUndoDreamId = null },
                )
            }
        }
    }
}

@Composable
private fun MemoryFileCardRow(
    file: MemoryFile,
    isEditing: Boolean,
    isConfirmingDelete: Boolean,
    editTitle: String,
    editCategory: String,
    editBody: String,
    controlsBusy: Boolean,
    onStartEdit: () -> Unit,
    onEditTitleChange: (String) -> Unit,
    onEditCategoryChange: (String) -> Unit,
    onEditBodyChange: (String) -> Unit,
    onSaveEdit: () -> Unit,
    onCancelEdit: () -> Unit,
    onRequestDelete: () -> Unit,
    onConfirmDelete: () -> Unit,
    onCancelDelete: () -> Unit,
) {
    val palette = LocalSpatialPalette.current
    val card = file.card
    val displayTitle = card?.title?.takeIf(String::isNotBlank) ?: file.name
    val displayBody = card?.body?.takeIf(String::isNotBlank) ?: file.content
    val hasStructuredRevision = card != null && !card.revision.isNullOrBlank()

    Column(
        modifier = Modifier
            .fillMaxWidth()
            .readingSurface(fill = palette.readingInset)
            .border(1.dp, palette.subtleBorder, RoundedCornerShape(SpatialTokens.CardRadius))
            .padding(horizontal = 20.dp, vertical = 16.dp),
        verticalArrangement = Arrangement.spacedBy(10.dp),
    ) {
        Row(
            modifier = Modifier.fillMaxWidth(),
            verticalAlignment = Alignment.CenterVertically,
            horizontalArrangement = Arrangement.spacedBy(10.dp),
        ) {
            Text(
                text = displayTitle,
                style = spatialSubtitleStyle(),
                color = PicoTheme.colorScheme.labelPrimary,
                maxLines = 1,
                overflow = TextOverflow.Ellipsis,
                modifier = Modifier.weight(1f),
            )
            val category = card?.category?.trim().orEmpty()
            if (category.isNotEmpty()) {
                MemoryBadgePill(
                    text = localizedMemoryCategoryLabel(category),
                    containerColor = palette.selectedSurface,
                    contentColor = palette.strongAccentInk,
                )
            }
            if (!file.updatedAt.isNullOrBlank()) {
                Text(
                    text = file.updatedAt!!.take(10),
                    style = spatialMetaStyle(),
                    color = PicoTheme.colorScheme.labelTertiary,
                    maxLines = 1,
                )
            }
        }

        if (isEditing) {
            if (hasStructuredRevision && card.editMetadata) {
                MemoryInlineTextField(
                    value = editTitle,
                    onValueChange = onEditTitleChange,
                    placeholder = stringResource(R.string.spacepro_memory_file_title_placeholder),
                    enabled = !controlsBusy,
                    singleLine = true,
                )
                MemoryInlineTextField(
                    value = editCategory,
                    onValueChange = onEditCategoryChange,
                    placeholder = stringResource(R.string.spacepro_memory_file_category_placeholder),
                    enabled = !controlsBusy,
                    singleLine = true,
                )
            }
            MemoryInlineTextField(
                value = editBody,
                onValueChange = onEditBodyChange,
                placeholder = stringResource(R.string.spacepro_memory_file_body_placeholder),
                enabled = !controlsBusy,
                singleLine = false,
                minLines = 3,
            )
            Row(horizontalArrangement = Arrangement.spacedBy(10.dp)) {
                val requiresTitle = hasStructuredRevision && card.editMetadata
                val canSaveCardEdit = !controlsBusy &&
                    editBody.trim().isNotEmpty() &&
                    (!requiresTitle || editTitle.trim().isNotEmpty())
                MemoryActionPill(
                    label = stringResource(R.string.spacepro_memory_save),
                    onClick = onSaveEdit,
                    enabled = canSaveCardEdit,
                    tone = MemoryPillTone.Primary,
                    compact = true,
                )
                MemoryActionPill(
                    label = stringResource(R.string.spacepro_memory_cancel),
                    onClick = onCancelEdit,
                    enabled = !controlsBusy,
                    tone = MemoryPillTone.Neutral,
                    compact = true,
                )
            }
        } else {
            if (displayBody.isNotBlank()) {
                Text(
                    text = displayBody.trim(),
                    style = spatialBodyStyle(),
                    color = PicoTheme.colorScheme.labelSecondary,
                    maxLines = 4,
                    overflow = TextOverflow.Ellipsis,
                )
            }
            if (isConfirmingDelete) {
                MemoryDestructiveConfirmRow(
                    prompt = stringResource(R.string.spacepro_memory_file_delete_confirm),
                    confirmLabel = stringResource(R.string.spacepro_memory_file_delete_confirm_cta),
                    busy = controlsBusy,
                    onConfirm = onConfirmDelete,
                    onCancel = onCancelDelete,
                )
            } else {
                Row(
                    modifier = Modifier.fillMaxWidth(),
                    verticalAlignment = Alignment.CenterVertically,
                    horizontalArrangement = Arrangement.spacedBy(10.dp),
                ) {
                    Text(
                        text = file.name,
                        style = spatialMetaStyle(),
                        color = PicoTheme.colorScheme.labelTertiary,
                        maxLines = 1,
                        overflow = TextOverflow.Ellipsis,
                        modifier = Modifier.weight(1f),
                    )
                    val editable = SpatialAssistantMemoryModel.isMemoryFileEditable(file)
                    if (editable) {
                        MemoryActionPill(
                            label = stringResource(R.string.spacepro_memory_edit),
                            onClick = onStartEdit,
                            enabled = !controlsBusy,
                            tone = MemoryPillTone.Neutral,
                            compact = true,
                        )
                    } else {
                        MemoryBadgePill(
                            text = stringResource(R.string.spacepro_memory_readonly_badge),
                            containerColor = palette.controlFill,
                            contentColor = palette.secondaryInk,
                        )
                    }
                    Spacer(modifier = Modifier.width(SpatialTokens.DestructiveGap - 10.dp))
                    MemoryActionPill(
                        label = stringResource(R.string.spacepro_memory_delete),
                        onClick = onRequestDelete,
                        enabled = !controlsBusy,
                        tone = MemoryPillTone.DangerSubtle,
                        compact = true,
                    )
                }
            }
        }
    }
}

@Composable
private fun MemoryDreamsCard(
    status: MemoryDreamStatus,
    runs: List<MemoryDreamRun>,
    confirmingUndoId: String?,
    controlsBusy: Boolean,
    onRequestUndo: (String) -> Unit,
    onConfirmUndo: (String) -> Unit,
    onCancelUndo: () -> Unit,
) {
    val palette = LocalSpatialPalette.current
    val phaseLabel = when (status.current.state) {
        MemoryDreamPhase.Off -> stringResource(R.string.spacepro_memory_dreams_phase_off)
        MemoryDreamPhase.Waiting -> stringResource(R.string.spacepro_memory_dreams_phase_waiting)
        MemoryDreamPhase.Running -> stringResource(R.string.spacepro_memory_dreams_phase_running)
        is MemoryDreamPhase.Unknown -> status.current.state.raw
    }
    Column(
        modifier = Modifier
            .fillMaxWidth()
            .readingSurface(fill = palette.readingInset)
            .border(1.dp, palette.subtleBorder, RoundedCornerShape(SpatialTokens.CardRadius))
            .padding(horizontal = 20.dp, vertical = 16.dp),
        verticalArrangement = Arrangement.spacedBy(10.dp),
    ) {
        Row(
            modifier = Modifier.fillMaxWidth(),
            verticalAlignment = Alignment.CenterVertically,
            horizontalArrangement = Arrangement.spacedBy(10.dp),
        ) {
            Text(
                text = stringResource(R.string.spacepro_memory_dreams_title),
                style = spatialSubtitleStyle(),
                color = PicoTheme.colorScheme.labelPrimary,
                modifier = Modifier.weight(1f),
            )
            MemoryBadgePill(
                text = phaseLabel,
                containerColor = palette.selectedSurface,
                contentColor = palette.strongAccentInk,
            )
        }
        runs.take(5).forEach { run ->
            val runId = run.id.raw
            val change = run.change
            val undoable = SpatialAssistantMemoryModel.isDreamUndoable(run)
            val confirming = confirmingUndoId == runId
            Column(
                modifier = Modifier
                    .fillMaxWidth()
                    .clip(RoundedCornerShape(SpatialTokens.ControlRadius))
                    .background(palette.controlFill)
                    .border(1.dp, palette.subtleBorder, RoundedCornerShape(SpatialTokens.ControlRadius))
                    .padding(horizontal = 14.dp, vertical = 12.dp),
                verticalArrangement = Arrangement.spacedBy(8.dp),
            ) {
                val summaryText = when {
                    change?.sourceDeleted == true -> stringResource(R.string.spacepro_memory_dreams_source_deleted)
                    !change?.summary.isNullOrBlank() -> change.summary.orEmpty()
                    else -> run.kind.raw
                }
                Text(
                    text = summaryText,
                    style = spatialBodyStyle(),
                    color = PicoTheme.colorScheme.labelPrimary,
                    maxLines = 3,
                    overflow = TextOverflow.Ellipsis,
                )
                if (confirming && undoable) {
                    MemoryDestructiveConfirmRow(
                        prompt = stringResource(R.string.spacepro_memory_dreams_undo_confirm),
                        confirmLabel = stringResource(R.string.spacepro_memory_dreams_undo_confirm_cta),
                        busy = controlsBusy,
                        onConfirm = { onConfirmUndo(runId) },
                        onCancel = onCancelUndo,
                    )
                } else {
                    Row(
                        modifier = Modifier.fillMaxWidth(),
                        verticalAlignment = Alignment.CenterVertically,
                        horizontalArrangement = Arrangement.spacedBy(10.dp),
                    ) {
                        val stamp = (run.finishedAt ?: run.startedAt).take(16).replace('T', ' ')
                        Text(
                            text = stamp,
                            style = spatialMetaStyle(),
                            color = PicoTheme.colorScheme.labelTertiary,
                            modifier = Modifier.weight(1f),
                            maxLines = 1,
                        )
                        if (undoable) {
                            MemoryActionPill(
                                label = stringResource(R.string.spacepro_memory_dreams_undo),
                                onClick = { onRequestUndo(runId) },
                                enabled = !controlsBusy,
                                tone = MemoryPillTone.DangerSubtle,
                                compact = true,
                            )
                        } else if (change != null) {
                            val statusRes = when (change.undo) {
                                MemoryDreamUndo.Undone -> R.string.spacepro_memory_dreams_status_undone
                                MemoryDreamUndo.Conflict -> R.string.spacepro_memory_dreams_status_conflict
                                MemoryDreamUndo.Expired -> R.string.spacepro_memory_dreams_status_expired
                                MemoryDreamUndo.Pending -> R.string.spacepro_memory_dreams_status_pending
                                else -> null
                            }
                            if (statusRes != null) {
                                MemoryBadgePill(
                                    text = stringResource(statusRes),
                                    containerColor = palette.readingInset,
                                    contentColor = palette.secondaryInk,
                                )
                            }
                        }
                    }
                }
            }
        }
    }
}

@OptIn(ExperimentalLayoutApi::class)
@Composable
private fun PlacesSectionBody(
    hubGen: Long,
    memoryState: SpatialAssistantMemoryState,
    controlsBusy: Boolean,
    actions: AssistantMemoryActions,
    modifier: Modifier = Modifier,
) {
    val palette = LocalSpatialPalette.current
    var draftManager by remember(hubGen) { mutableStateOf(memoryState.loadedManager) }
    var editingPlaceId by remember(hubGen) { mutableStateOf<String?>(null) }
    var editName by remember(hubGen) { mutableStateOf("") }
    var editAddress by remember(hubGen) { mutableStateOf("") }
    var editLat by remember(hubGen) { mutableStateOf("") }
    var editLon by remember(hubGen) { mutableStateOf("") }
    var editRadius by remember(hubGen) { mutableIntStateOf(SavedPlace.DEFAULT_RADIUS) }
    var confirmingDeletePlaceId by remember(hubGen) { mutableStateOf<String?>(null) }

    var newName by remember(hubGen) { mutableStateOf("") }
    var newAddress by remember(hubGen) { mutableStateOf("") }
    var newLat by remember(hubGen) { mutableStateOf("") }
    var newLon by remember(hubGen) { mutableStateOf("") }
    var newRadius by remember(hubGen) { mutableIntStateOf(SavedPlace.DEFAULT_RADIUS) }

    val hasUnsavedPlaceDraft = editingPlaceId != null ||
        newName.isNotBlank() ||
        newAddress.isNotBlank() ||
        newLat.isNotBlank() ||
        newLon.isNotBlank()
    val managerMismatched = draftManager != memoryState.loadedManager

    LaunchedEffect(memoryState.loadedManager) {
        if (memoryState.loadedManager != draftManager && !hasUnsavedPlaceDraft) {
            draftManager = memoryState.loadedManager
            confirmingDeletePlaceId = null
        }
    }

    LaunchedEffect(memoryState.feedbackNonce, memoryState.feedbackKind) {
        when (memoryState.feedbackKind) {
            SpatialAssistantMemoryNoticeKind.PlaceCreated -> {
                newName = ""
                newAddress = ""
                newLat = ""
                newLon = ""
                newRadius = SavedPlace.DEFAULT_RADIUS
            }
            SpatialAssistantMemoryNoticeKind.PlaceUpdated -> {
                editingPlaceId = null
            }
            else -> Unit
        }
    }

    LaunchedEffect(memoryState.places, managerMismatched) {
        if (!managerMismatched) {
            val ids = memoryState.places.mapTo(HashSet()) { it.id }
            if (editingPlaceId != null && editingPlaceId !in ids) editingPlaceId = null
            if (confirmingDeletePlaceId != null && confirmingDeletePlaceId !in ids) confirmingDeletePlaceId = null
        }
    }

    if (!memoryState.placesSupported) {
        WorkbenchEmptyCard(message = stringResource(R.string.spacepro_memory_unsupported))
        return
    }

    LazyColumn(
        modifier = modifier,
        verticalArrangement = Arrangement.spacedBy(SpatialTokens.GapCozy),
        contentPadding = PaddingValues(bottom = 72.dp),
    ) {
        if (managerMismatched) {
            item(key = "places_manager_mismatch") {
                ManagerDraftMismatchBanner(
                    controlsBusy = controlsBusy,
                    onDiscardAndAdopt = {
                        draftManager = memoryState.loadedManager
                        editingPlaceId = null
                        confirmingDeletePlaceId = null
                        newName = ""
                        newAddress = ""
                        newLat = ""
                        newLon = ""
                        newRadius = SavedPlace.DEFAULT_RADIUS
                    },
                )
            }
        }
        if (memoryState.places.isEmpty()) {
            item(key = "places_empty") {
                WorkbenchEmptyCard(message = stringResource(R.string.spacepro_memory_places_empty))
            }
        } else {
            items(memoryState.places, key = { "place:${it.id}" }) { place ->
                val isEditing = editingPlaceId == place.id
                val isConfirmingDelete = confirmingDeletePlaceId == place.id
                Column(
                    modifier = Modifier
                        .fillMaxWidth()
                        .readingSurface(fill = palette.readingInset)
                        .border(1.dp, palette.subtleBorder, RoundedCornerShape(SpatialTokens.CardRadius))
                        .padding(horizontal = 20.dp, vertical = 16.dp),
                    verticalArrangement = Arrangement.spacedBy(10.dp),
                ) {
                    Row(
                        modifier = Modifier.fillMaxWidth(),
                        verticalAlignment = Alignment.CenterVertically,
                        horizontalArrangement = Arrangement.spacedBy(10.dp),
                    ) {
                        Text(
                            text = place.name,
                            style = spatialSubtitleStyle(),
                            color = PicoTheme.colorScheme.labelPrimary,
                            maxLines = 1,
                            overflow = TextOverflow.Ellipsis,
                            modifier = Modifier.weight(1f),
                        )
                        MemoryBadgePill(
                            text = stringResource(R.string.spacepro_memory_place_radius_fmt, place.radiusMeters),
                            containerColor = palette.selectedSurface,
                            contentColor = palette.strongAccentInk,
                        )
                    }
                    if (isEditing) {
                        PlaceEditorFields(
                            name = editName,
                            address = editAddress,
                            latText = editLat,
                            lonText = editLon,
                            radiusMeters = editRadius,
                            enabled = !controlsBusy,
                            onNameChange = { editName = it },
                            onAddressChange = { editAddress = it },
                            onLatChange = { editLat = it },
                            onLonChange = { editLon = it },
                            onRadiusChange = { editRadius = it },
                        )
                        val canSave = !controlsBusy && !managerMismatched && SpatialAssistantMemoryModel.validatePlace(
                            id = place.id,
                            name = editName,
                            address = editAddress,
                            latitudeText = editLat,
                            longitudeText = editLon,
                            radiusMeters = editRadius,
                        ) != null
                        Row(horizontalArrangement = Arrangement.spacedBy(10.dp)) {
                            MemoryActionPill(
                                label = stringResource(R.string.spacepro_memory_save),
                                onClick = {
                                    actions.onSavePlace(place.id, editName, editAddress, editLat, editLon, editRadius)
                                },
                                enabled = canSave,
                                tone = MemoryPillTone.Primary,
                                compact = true,
                            )
                            MemoryActionPill(
                                label = stringResource(R.string.spacepro_memory_cancel),
                                onClick = { editingPlaceId = null },
                                enabled = !controlsBusy,
                                tone = MemoryPillTone.Neutral,
                                compact = true,
                            )
                        }
                    } else {
                        if (place.address.isNotBlank()) {
                            Text(
                                text = place.address,
                                style = spatialBodyStyle(),
                                color = PicoTheme.colorScheme.labelSecondary,
                                maxLines = 2,
                                overflow = TextOverflow.Ellipsis,
                            )
                        }
                        if (isConfirmingDelete) {
                            MemoryDestructiveConfirmRow(
                                prompt = stringResource(R.string.spacepro_memory_place_delete_confirm),
                                confirmLabel = stringResource(R.string.spacepro_memory_place_delete_confirm_cta),
                                busy = controlsBusy,
                                onConfirm = {
                                    confirmingDeletePlaceId = null
                                    actions.onDeletePlace(place.id)
                                },
                                onCancel = { confirmingDeletePlaceId = null },
                            )
                        } else {
                            Row(
                                modifier = Modifier.fillMaxWidth(),
                                verticalAlignment = Alignment.CenterVertically,
                                horizontalArrangement = Arrangement.spacedBy(10.dp),
                            ) {
                                Text(
                                    text = stringResource(
                                        R.string.spacepro_memory_place_coords_fmt,
                                        place.latitude,
                                        place.longitude,
                                    ),
                                    style = spatialMetaStyle(),
                                    color = PicoTheme.colorScheme.labelTertiary,
                                    modifier = Modifier.weight(1f),
                                )
                                MemoryActionPill(
                                    label = stringResource(R.string.spacepro_memory_edit),
                                    onClick = {
                                        confirmingDeletePlaceId = null
                                        editingPlaceId = place.id
                                        editName = place.name
                                        editAddress = place.address
                                        editLat = place.latitude.toString()
                                        editLon = place.longitude.toString()
                                        editRadius = place.radiusMeters.coerceIn(SavedPlace.RADIUS_RANGE)
                                    },
                                    enabled = !controlsBusy && !managerMismatched,
                                    tone = MemoryPillTone.Neutral,
                                    compact = true,
                                )
                                Spacer(modifier = Modifier.width(SpatialTokens.DestructiveGap - 10.dp))
                                MemoryActionPill(
                                    label = stringResource(R.string.spacepro_memory_delete),
                                    onClick = {
                                        editingPlaceId = null
                                        confirmingDeletePlaceId = place.id
                                    },
                                    enabled = !controlsBusy && !managerMismatched,
                                    tone = MemoryPillTone.DangerSubtle,
                                    compact = true,
                                )
                            }
                        }
                    }
                }
            }
        }

        item(key = "place_add_card") {
            Column(
                modifier = Modifier
                    .fillMaxWidth()
                    .readingSurface(fill = palette.readingInset)
                    .border(1.dp, palette.subtleBorder, RoundedCornerShape(SpatialTokens.CardRadius))
                    .padding(horizontal = 20.dp, vertical = 16.dp),
                verticalArrangement = Arrangement.spacedBy(10.dp),
            ) {
                Text(
                    text = stringResource(R.string.spacepro_memory_place_add_title),
                    style = spatialSubtitleStyle(),
                    color = PicoTheme.colorScheme.labelPrimary,
                )
                PlaceEditorFields(
                    name = newName,
                    address = newAddress,
                    latText = newLat,
                    lonText = newLon,
                    radiusMeters = newRadius,
                    enabled = !controlsBusy,
                    onNameChange = { newName = it },
                    onAddressChange = { newAddress = it },
                    onLatChange = { newLat = it },
                    onLonChange = { newLon = it },
                    onRadiusChange = { newRadius = it },
                )
                val canAdd = !controlsBusy && !managerMismatched && SpatialAssistantMemoryModel.validatePlace(
                    id = "",
                    name = newName,
                    address = newAddress,
                    latitudeText = newLat,
                    longitudeText = newLon,
                    radiusMeters = newRadius,
                ) != null
                MemoryActionPill(
                    label = stringResource(R.string.spacepro_memory_place_save_cta),
                    onClick = { actions.onSavePlace("", newName, newAddress, newLat, newLon, newRadius) },
                    enabled = canAdd,
                    tone = MemoryPillTone.Primary,
                )
            }
        }
    }
}

@OptIn(ExperimentalLayoutApi::class)
@Composable
private fun PlaceEditorFields(
    name: String,
    address: String,
    latText: String,
    lonText: String,
    radiusMeters: Int,
    enabled: Boolean,
    onNameChange: (String) -> Unit,
    onAddressChange: (String) -> Unit,
    onLatChange: (String) -> Unit,
    onLonChange: (String) -> Unit,
    onRadiusChange: (Int) -> Unit,
) {
    Column(verticalArrangement = Arrangement.spacedBy(8.dp)) {
        MemoryInlineTextField(
            value = name,
            onValueChange = onNameChange,
            placeholder = stringResource(R.string.spacepro_memory_place_name_placeholder),
            enabled = enabled,
            singleLine = true,
        )
        MemoryInlineTextField(
            value = address,
            onValueChange = onAddressChange,
            placeholder = stringResource(R.string.spacepro_memory_place_address_placeholder),
            enabled = enabled,
            singleLine = true,
        )
        Row(
            modifier = Modifier.fillMaxWidth(),
            horizontalArrangement = Arrangement.spacedBy(10.dp),
        ) {
            MemoryInlineTextField(
                value = latText,
                onValueChange = onLatChange,
                placeholder = stringResource(R.string.spacepro_memory_place_lat_placeholder),
                enabled = enabled,
                singleLine = true,
                modifier = Modifier.weight(1f),
            )
            MemoryInlineTextField(
                value = lonText,
                onValueChange = onLonChange,
                placeholder = stringResource(R.string.spacepro_memory_place_lon_placeholder),
                enabled = enabled,
                singleLine = true,
                modifier = Modifier.weight(1f),
            )
        }
        Text(
            text = stringResource(R.string.spacepro_memory_place_radius_label),
            style = spatialMetaStyle(),
            color = PicoTheme.colorScheme.labelSecondary,
        )
        FlowRow(
            horizontalArrangement = Arrangement.spacedBy(8.dp),
            verticalArrangement = Arrangement.spacedBy(8.dp),
        ) {
            SavedPlace.PRESET_RADII.forEach { preset ->
                val selected = radiusMeters == preset
                MemoryActionPill(
                    label = "${preset}m",
                    onClick = { onRadiusChange(preset) },
                    enabled = enabled,
                    tone = if (selected) MemoryPillTone.Selected else MemoryPillTone.Neutral,
                    isSelected = selected,
                    compact = true,
                )
            }
        }
    }
}

@OptIn(ExperimentalLayoutApi::class)
@Composable
private fun SpacesSectionBody(
    hubGen: Long,
    memoryState: SpatialAssistantMemoryState,
    controlsBusy: Boolean,
    actions: AssistantMemoryActions,
    modifier: Modifier = Modifier,
) {
    val palette = LocalSpatialPalette.current
    var editingTrackSlug by remember(hubGen) { mutableStateOf<String?>(null) }
    var editTrackRevision by remember(hubGen) { mutableStateOf(0L) }
    var editTrackTitle by remember(hubGen) { mutableStateOf("") }
    var editTrackDesc by remember(hubGen) { mutableStateOf("") }
    var editTrackCategories by remember(hubGen) { mutableStateOf<Set<String>>(emptySet()) }
    var confirmingArchiveSlug by remember(hubGen) { mutableStateOf<String?>(null) }
    var activeSpaceMdDirty by remember(hubGen) { mutableStateOf(false) }
    var pinnedDirtyTrack by remember(hubGen) { mutableStateOf<Track?>(null) }
    var pendingSwitchTrackSlug by remember(hubGen) { mutableStateOf<String?>(null) }

    val selectedTrack = memoryState.selectedTrack
    LaunchedEffect(activeSpaceMdDirty, selectedTrack) {
        if (activeSpaceMdDirty && pinnedDirtyTrack == null && selectedTrack != null) {
            pinnedDirtyTrack = selectedTrack
        } else if (!activeSpaceMdDirty) {
            pinnedDirtyTrack = null
            pendingSwitchTrackSlug = null
        }
    }

    val availableKinds = remember(memoryState.trackKinds) { Tracks.spaceKinds(memoryState.trackKinds) }
    var newSpaceTitle by remember(hubGen) { mutableStateOf("") }
    var newSpaceSlug by remember(hubGen) { mutableStateOf("") }
    var newSpaceKind by remember(hubGen) { mutableStateOf(Tracks.DEFAULT_KIND) }
    var newSpaceDesc by remember(hubGen) { mutableStateOf("") }
    var newSpaceCategories by remember(hubGen) { mutableStateOf<Set<String>>(emptySet()) }

    LaunchedEffect(availableKinds) {
        newSpaceKind = Tracks.reconcileKind(newSpaceKind, availableKinds)
    }

    LaunchedEffect(memoryState.feedbackNonce, memoryState.feedbackKind) {
        when (memoryState.feedbackKind) {
            SpatialAssistantMemoryNoticeKind.SpaceCreated -> {
                newSpaceTitle = ""
                newSpaceSlug = ""
                newSpaceDesc = ""
                newSpaceCategories = emptySet()
            }
            SpatialAssistantMemoryNoticeKind.SpaceUpdated -> {
                editingTrackSlug = null
            }
            else -> Unit
        }
    }

    LaunchedEffect(memoryState.tracks) {
        val slugs = memoryState.tracks.mapTo(HashSet()) { it.slug }
        if (editingTrackSlug != null && editingTrackSlug !in slugs) editingTrackSlug = null
        if (confirmingArchiveSlug != null && confirmingArchiveSlug !in slugs) confirmingArchiveSlug = null
        if (pendingSwitchTrackSlug != null && pendingSwitchTrackSlug !in slugs) pendingSwitchTrackSlug = null
    }

    if (!memoryState.tracksSupported) {
        WorkbenchEmptyCard(message = stringResource(R.string.spacepro_memory_unsupported))
        return
    }

    LazyColumn(
        modifier = modifier,
        verticalArrangement = Arrangement.spacedBy(SpatialTokens.GapCozy),
        contentPadding = PaddingValues(bottom = 72.dp),
    ) {
        if (memoryState.isSecondaryManager) {
            item(key = "default_manager_note") {
                Row(
                    modifier = Modifier
                        .fillMaxWidth()
                        .readingSurface(fill = palette.selectedSurface)
                        .border(1.dp, palette.subtleBorder, RoundedCornerShape(SpatialTokens.CardRadius))
                        .padding(horizontal = 16.dp, vertical = 10.dp),
                ) {
                    Text(
                        text = stringResource(R.string.spacepro_memory_spaces_default_manager_note),
                        style = spatialMetaStyle().copy(fontWeight = FontWeight.SemiBold),
                        color = palette.strongAccentInk,
                    )
                }
            }
        }

        if (memoryState.tracks.isEmpty()) {
            item(key = "spaces_empty") {
                WorkbenchEmptyCard(message = stringResource(R.string.spacepro_memory_spaces_empty))
            }
        } else {
            items(memoryState.tracks, key = { "track:${it.slug}" }) { track ->
                val isSelected = memoryState.selectedTrackSlug == track.slug
                val isEditing = editingTrackSlug == track.slug
                val isConfirmingArchive = confirmingArchiveSlug == track.slug
                TrackCardRow(
                    track = track,
                    isSelected = isSelected,
                    isEditing = isEditing,
                    isConfirmingArchive = isConfirmingArchive,
                    editTitle = if (isEditing) editTrackTitle else "",
                    editDesc = if (isEditing) editTrackDesc else "",
                    editCategories = if (isEditing) editTrackCategories else emptySet(),
                    controlsBusy = controlsBusy,
                    onSelect = {
                        val currentEditorSlug = pinnedDirtyTrack?.slug ?: memoryState.selectedTrackSlug
                        if (activeSpaceMdDirty && currentEditorSlug != track.slug) {
                            pendingSwitchTrackSlug = track.slug
                        } else {
                            pendingSwitchTrackSlug = null
                            actions.onSelectTrack(track.slug)
                        }
                    },
                    onStartEdit = {
                        confirmingArchiveSlug = null
                        editingTrackSlug = track.slug
                        editTrackRevision = track.revision
                        editTrackTitle = track.title
                        editTrackDesc = track.description
                        editTrackCategories = track.defaultCategories.toSet()
                    },
                    onEditTitleChange = { editTrackTitle = it },
                    onEditDescChange = { editTrackDesc = it },
                    onToggleEditCategory = { cat ->
                        editTrackCategories = if (cat in editTrackCategories) editTrackCategories - cat else editTrackCategories + cat
                    },
                    onSaveEdit = {
                        actions.onUpdateTrack(
                            track.slug,
                            editTrackRevision,
                            editTrackTitle,
                            editTrackDesc,
                            editTrackCategories.toList(),
                        )
                    },
                    onCancelEdit = { editingTrackSlug = null },
                    onRequestArchive = {
                        editingTrackSlug = null
                        confirmingArchiveSlug = track.slug
                    },
                    onConfirmArchive = {
                        confirmingArchiveSlug = null
                        actions.onToggleArchiveTrack(track.slug, track.revision, true)
                    },
                    onCancelArchive = { confirmingArchiveSlug = null },
                    onRestore = { actions.onToggleArchiveTrack(track.slug, track.revision, false) },
                )
            }
        }

        val switchTargetSlug = pendingSwitchTrackSlug
        if (switchTargetSlug != null && activeSpaceMdDirty) {
            item(key = "spacemd_switch_confirm") {
                MemoryDestructiveConfirmRow(
                    prompt = stringResource(R.string.spacepro_memory_spacemd_switch_confirm),
                    confirmLabel = stringResource(R.string.spacepro_memory_spacemd_switch_confirm_cta),
                    busy = controlsBusy,
                    onConfirm = {
                        pendingSwitchTrackSlug = null
                        pinnedDirtyTrack = null
                        activeSpaceMdDirty = false
                        actions.onSelectTrack(switchTargetSlug)
                    },
                    onCancel = { pendingSwitchTrackSlug = null },
                )
            }
        }

        // P2-3: While unsaved SPACE.md edits exist, keep the editor track pinned across server-side
        // selection/archival changes so unsaved text is never silently disposed without explicit discard.
        val editorTrack = if (activeSpaceMdDirty && pinnedDirtyTrack != null) pinnedDirtyTrack else selectedTrack
        val remoteSelectionChanged = activeSpaceMdDirty &&
            pinnedDirtyTrack != null &&
            memoryState.selectedTrackSlug != pinnedDirtyTrack!!.slug
        if (editorTrack != null) {
            item(key = "spacemd:${editorTrack.slug}") {
                SpaceMdEditorCard(
                    hubGen = hubGen,
                    track = editorTrack,
                    spaceMd = if (remoteSelectionChanged) null else memoryState.selectedSpaceMd,
                    reloadNonce = memoryState.spaceMdReloadNonce,
                    loading = if (remoteSelectionChanged) false else memoryState.spaceMdLoading,
                    error = if (remoteSelectionChanged) null else memoryState.spaceMdError,
                    conflictNotice = !remoteSelectionChanged && memoryState.spaceMdConflictNotice,
                    remoteSelectionChanged = remoteSelectionChanged,
                    controlsBusy = controlsBusy,
                    onDirtyChange = { dirty ->
                        activeSpaceMdDirty = dirty
                        if (dirty && pinnedDirtyTrack == null) pinnedDirtyTrack = editorTrack
                        if (!dirty) pinnedDirtyTrack = null
                    },
                    onDiscardRemoteSelectionDraft = {
                        pinnedDirtyTrack = null
                        activeSpaceMdDirty = false
                        pendingSwitchTrackSlug = null
                    },
                    onReload = { actions.onReloadSpaceMd(editorTrack.slug) },
                    onSave = { baseDigest, originalContent, humanEdits ->
                        actions.onSaveSpaceMd(editorTrack.slug, baseDigest, originalContent, humanEdits)
                    },
                )
            }
        }

        item(key = "space_create_card") {
            val existingSlugs = remember(memoryState.tracks) {
                memoryState.tracks.mapTo(HashSet()) { it.slug.lowercase() }
            }
            val suggestedSlug = remember(newSpaceTitle, existingSlugs) {
                if (newSpaceTitle.trim().isNotEmpty()) {
                    Tracks.suggestSlug(newSpaceTitle, existingSlugs)
                } else {
                    ""
                }
            }
            Column(
                modifier = Modifier
                    .fillMaxWidth()
                    .readingSurface(fill = palette.readingInset)
                    .border(1.dp, palette.subtleBorder, RoundedCornerShape(SpatialTokens.CardRadius))
                    .padding(horizontal = 20.dp, vertical = 16.dp),
                verticalArrangement = Arrangement.spacedBy(10.dp),
            ) {
                Text(
                    text = stringResource(R.string.spacepro_memory_space_create_title),
                    style = spatialSubtitleStyle(),
                    color = PicoTheme.colorScheme.labelPrimary,
                )
                MemoryInlineTextField(
                    value = newSpaceTitle,
                    onValueChange = { newSpaceTitle = it },
                    placeholder = stringResource(R.string.spacepro_memory_space_title_placeholder),
                    enabled = !controlsBusy,
                    singleLine = true,
                )
                MemoryInlineTextField(
                    value = newSpaceSlug,
                    onValueChange = { newSpaceSlug = it },
                    placeholder = suggestedSlug.ifEmpty { stringResource(R.string.spacepro_memory_space_slug_placeholder) },
                    enabled = !controlsBusy,
                    singleLine = true,
                )
                MemoryInlineTextField(
                    value = newSpaceDesc,
                    onValueChange = { newSpaceDesc = it },
                    placeholder = stringResource(R.string.spacepro_memory_space_desc_placeholder),
                    enabled = !controlsBusy,
                    singleLine = true,
                )
                if (availableKinds.isNotEmpty()) {
                    Text(
                        text = stringResource(R.string.spacepro_memory_space_kind_label),
                        style = spatialMetaStyle(),
                        color = PicoTheme.colorScheme.labelSecondary,
                    )
                    FlowRow(
                        horizontalArrangement = Arrangement.spacedBy(8.dp),
                        verticalArrangement = Arrangement.spacedBy(8.dp),
                    ) {
                        availableKinds.forEach { kind ->
                            val selected = newSpaceKind == kind.slug
                            MemoryActionPill(
                                label = kind.title.ifBlank { kind.slug },
                                onClick = { newSpaceKind = kind.slug },
                                enabled = !controlsBusy,
                                tone = if (selected) MemoryPillTone.Selected else MemoryPillTone.Neutral,
                                isSelected = selected,
                                compact = true,
                            )
                        }
                    }
                }
                Text(
                    text = stringResource(R.string.spacepro_memory_space_categories_label),
                    style = spatialMetaStyle(),
                    color = PicoTheme.colorScheme.labelSecondary,
                )
                FlowRow(
                    horizontalArrangement = Arrangement.spacedBy(8.dp),
                    verticalArrangement = Arrangement.spacedBy(8.dp),
                ) {
                    Tracks.INFO_CATEGORIES.forEach { cat ->
                        val selected = cat in newSpaceCategories
                        MemoryActionPill(
                            label = localizedInfoCategoryLabel(cat),
                            onClick = {
                                newSpaceCategories = if (selected) newSpaceCategories - cat else newSpaceCategories + cat
                            },
                            enabled = !controlsBusy,
                            tone = if (selected) MemoryPillTone.Selected else MemoryPillTone.Neutral,
                            isSelected = selected,
                            compact = true,
                        )
                    }
                }
                val canCreate = !controlsBusy && newSpaceTitle.trim().isNotEmpty()
                MemoryActionPill(
                    label = stringResource(R.string.spacepro_memory_space_create_cta),
                    onClick = {
                        actions.onCreateTrack(
                            newSpaceTitle,
                            newSpaceSlug,
                            newSpaceKind,
                            newSpaceDesc,
                            newSpaceCategories.toList(),
                        )
                    },
                    enabled = canCreate,
                    tone = MemoryPillTone.Primary,
                )
            }
        }
    }
}

@OptIn(ExperimentalLayoutApi::class)
@Composable
private fun TrackCardRow(
    track: Track,
    isSelected: Boolean,
    isEditing: Boolean,
    isConfirmingArchive: Boolean,
    editTitle: String,
    editDesc: String,
    editCategories: Set<String>,
    controlsBusy: Boolean,
    onSelect: () -> Unit,
    onStartEdit: () -> Unit,
    onEditTitleChange: (String) -> Unit,
    onEditDescChange: (String) -> Unit,
    onToggleEditCategory: (String) -> Unit,
    onSaveEdit: () -> Unit,
    onCancelEdit: () -> Unit,
    onRequestArchive: () -> Unit,
    onConfirmArchive: () -> Unit,
    onCancelArchive: () -> Unit,
    onRestore: () -> Unit,
) {
    val palette = LocalSpatialPalette.current
    val borderColor = if (isSelected) palette.accent else palette.subtleBorder
    Column(
        modifier = Modifier
            .fillMaxWidth()
            .readingSurface(fill = palette.readingInset)
            .border(if (isSelected) 1.5.dp else 1.dp, borderColor, RoundedCornerShape(SpatialTokens.CardRadius))
            .padding(horizontal = 20.dp, vertical = 16.dp),
        verticalArrangement = Arrangement.spacedBy(10.dp),
    ) {
        Row(
            modifier = Modifier.fillMaxWidth(),
            verticalAlignment = Alignment.CenterVertically,
            horizontalArrangement = Arrangement.spacedBy(8.dp),
        ) {
            Text(
                text = track.name,
                style = spatialSubtitleStyle(),
                color = PicoTheme.colorScheme.labelPrimary,
                maxLines = 1,
                overflow = TextOverflow.Ellipsis,
                modifier = Modifier.weight(1f),
            )
            if (track.builtin) {
                MemoryBadgePill(
                    text = stringResource(R.string.spacepro_memory_space_builtin_badge),
                    containerColor = palette.selectedSurface,
                    contentColor = palette.strongAccentInk,
                )
            }
            if (track.archived) {
                MemoryBadgePill(
                    text = stringResource(R.string.spacepro_memory_space_archived_badge),
                    containerColor = palette.controlFill,
                    contentColor = palette.secondaryInk,
                )
            }
        }

        if (isEditing) {
            MemoryInlineTextField(
                value = editTitle,
                onValueChange = onEditTitleChange,
                placeholder = stringResource(R.string.spacepro_memory_space_title_placeholder),
                enabled = !controlsBusy,
                singleLine = true,
            )
            MemoryInlineTextField(
                value = editDesc,
                onValueChange = onEditDescChange,
                placeholder = stringResource(R.string.spacepro_memory_space_desc_placeholder),
                enabled = !controlsBusy,
                singleLine = true,
            )
            FlowRow(
                horizontalArrangement = Arrangement.spacedBy(8.dp),
                verticalArrangement = Arrangement.spacedBy(8.dp),
            ) {
                Tracks.INFO_CATEGORIES.forEach { cat ->
                    val selected = cat in editCategories
                    MemoryActionPill(
                        label = localizedInfoCategoryLabel(cat),
                        onClick = { onToggleEditCategory(cat) },
                        enabled = !controlsBusy,
                        tone = if (selected) MemoryPillTone.Selected else MemoryPillTone.Neutral,
                        isSelected = selected,
                        compact = true,
                    )
                }
            }
            Row(horizontalArrangement = Arrangement.spacedBy(10.dp)) {
                MemoryActionPill(
                    label = stringResource(R.string.spacepro_memory_save),
                    onClick = onSaveEdit,
                    enabled = !controlsBusy && editTitle.trim().isNotEmpty(),
                    tone = MemoryPillTone.Primary,
                    compact = true,
                )
                MemoryActionPill(
                    label = stringResource(R.string.spacepro_memory_cancel),
                    onClick = onCancelEdit,
                    enabled = !controlsBusy,
                    tone = MemoryPillTone.Neutral,
                    compact = true,
                )
            }
        } else {
            if (track.description.isNotBlank()) {
                Text(
                    text = track.description,
                    style = spatialBodyStyle(),
                    color = PicoTheme.colorScheme.labelSecondary,
                    maxLines = 2,
                    overflow = TextOverflow.Ellipsis,
                )
            }
            if (track.defaultCategories.isNotEmpty()) {
                FlowRow(
                    horizontalArrangement = Arrangement.spacedBy(6.dp),
                    verticalArrangement = Arrangement.spacedBy(6.dp),
                ) {
                    track.defaultCategories.forEach { cat ->
                        MemoryBadgePill(
                            text = localizedInfoCategoryLabel(cat),
                            containerColor = palette.selectedSurface,
                            contentColor = palette.strongAccentInk,
                        )
                    }
                }
            }
            if (isConfirmingArchive) {
                MemoryDestructiveConfirmRow(
                    prompt = stringResource(R.string.spacepro_memory_space_archive_confirm),
                    confirmLabel = stringResource(R.string.spacepro_memory_space_archive_confirm_cta),
                    busy = controlsBusy,
                    onConfirm = onConfirmArchive,
                    onCancel = onCancelArchive,
                )
            } else {
                FlowRow(
                    horizontalArrangement = Arrangement.spacedBy(10.dp),
                    verticalArrangement = Arrangement.spacedBy(8.dp),
                ) {
                    MemoryActionPill(
                        label = stringResource(R.string.spacepro_memory_space_open_md),
                        onClick = { if (!isSelected) onSelect() },
                        enabled = !controlsBusy,
                        tone = if (isSelected) MemoryPillTone.Primary else MemoryPillTone.Neutral,
                        isSelected = isSelected,
                        compact = true,
                    )
                    MemoryActionPill(
                        label = stringResource(R.string.spacepro_memory_edit),
                        onClick = onStartEdit,
                        enabled = !controlsBusy,
                        tone = MemoryPillTone.Neutral,
                        compact = true,
                    )
                    if (track.archived) {
                        MemoryActionPill(
                            label = stringResource(R.string.spacepro_memory_space_restore),
                            onClick = onRestore,
                            enabled = !controlsBusy,
                            tone = MemoryPillTone.Primary,
                            compact = true,
                        )
                    } else if (!track.builtin) {
                        MemoryActionPill(
                            label = stringResource(R.string.spacepro_memory_space_archive),
                            onClick = onRequestArchive,
                            enabled = !controlsBusy,
                            tone = MemoryPillTone.DangerSubtle,
                            compact = true,
                        )
                    }
                }
            }
        }
    }
}

@Composable
private fun ManagerDraftMismatchBanner(
    controlsBusy: Boolean,
    onDiscardAndAdopt: () -> Unit,
) {
    val palette = LocalSpatialPalette.current
    Column(
        modifier = Modifier
            .fillMaxWidth()
            .readingSurface(fill = palette.dangerContainer)
            .border(1.dp, palette.dangerAccent.copy(alpha = 0.45f), RoundedCornerShape(SpatialTokens.CardRadius))
            .padding(horizontal = 16.dp, vertical = 12.dp),
        verticalArrangement = Arrangement.spacedBy(8.dp),
    ) {
        Text(
            text = stringResource(R.string.spacepro_memory_manager_changed_banner),
            style = spatialMetaStyle().copy(fontWeight = FontWeight.SemiBold),
            color = if (palette.isDark) Color(0xFFFFB4AE) else palette.dangerAccent,
        )
        MemoryActionPill(
            label = stringResource(R.string.spacepro_memory_manager_discard_cta),
            onClick = onDiscardAndAdopt,
            enabled = !controlsBusy,
            tone = MemoryPillTone.DangerSolid,
            compact = true,
        )
    }
}

@Composable
private fun SpaceMdEditorCard(
    hubGen: Long,
    track: Track,
    spaceMd: SpaceMd?,
    reloadNonce: Long,
    loading: Boolean,
    error: SpaceMdError?,
    conflictNotice: Boolean,
    remoteSelectionChanged: Boolean = false,
    controlsBusy: Boolean,
    onDirtyChange: (Boolean) -> Unit = {},
    onDiscardRemoteSelectionDraft: () -> Unit = {},
    onReload: () -> Unit,
    onSave: (baseDigest: String, originalContent: String, humanEdits: Map<Int, String>) -> Unit,
) {
    val palette = LocalSpatialPalette.current
    var syncedDigest by remember(hubGen, track.slug) { mutableStateOf(spaceMd?.digest.orEmpty()) }
    var syncedContent by remember(hubGen, track.slug) { mutableStateOf(spaceMd?.content.orEmpty()) }
    var syncedHasDoc by remember(hubGen, track.slug) { mutableStateOf(spaceMd != null) }
    var lastAppliedReloadNonce by remember(hubGen, track.slug) { mutableStateOf(reloadNonce) }
    var remoteChangedWhileDirty by remember(hubGen, track.slug) { mutableStateOf(false) }
    var confirmingReload by remember(hubGen, track.slug) { mutableStateOf(false) }

    val syncedFields = remember(syncedContent) { SpaceMdText.editable(SpaceMdText.split(syncedContent)) }
    val edits = remember(hubGen, track.slug) {
        mutableStateMapOf<Int, String>().apply {
            syncedFields.editable.forEach { idx ->
                val part = syncedFields.parts.getOrNull(idx) as? SpaceMdPart.Human
                if (part != null) put(idx, part.text)
            }
        }
    }

    val isDirty = syncedHasDoc && syncedFields.editable.any { idx ->
        val original = (syncedFields.parts.getOrNull(idx) as? SpaceMdPart.Human)?.text.orEmpty()
        (edits[idx] ?: original) != original
    }

    LaunchedEffect(isDirty) {
        onDirtyChange(isDirty)
    }

    LaunchedEffect(spaceMd, reloadNonce) {
        if (spaceMd == null) {
            if (!isDirty) {
                syncedHasDoc = false
                syncedDigest = ""
                syncedContent = ""
                edits.clear()
                remoteChangedWhileDirty = false
                confirmingReload = false
            }
            return@LaunchedEffect
        }
        val explicitReloadOrSave = reloadNonce != lastAppliedReloadNonce
        val contentOrDigestChanged = !syncedHasDoc || spaceMd.digest != syncedDigest || spaceMd.content != syncedContent
        if (explicitReloadOrSave || !isDirty) {
            val nextFields = SpaceMdText.editable(SpaceMdText.split(spaceMd.content))
            syncedHasDoc = true
            syncedDigest = spaceMd.digest
            syncedContent = spaceMd.content
            edits.clear()
            nextFields.editable.forEach { idx ->
                val part = nextFields.parts.getOrNull(idx) as? SpaceMdPart.Human
                if (part != null) edits[idx] = part.text
            }
            lastAppliedReloadNonce = reloadNonce
            remoteChangedWhileDirty = false
            confirmingReload = false
        } else if (contentOrDigestChanged) {
            // Preserve unsaved user edits during background refresh and warn about remote change.
            remoteChangedWhileDirty = true
        }
    }

    val showConflictBanner = conflictNotice || remoteChangedWhileDirty

    Column(
        modifier = Modifier
            .fillMaxWidth()
            .readingSurface(fill = palette.readingInset)
            .border(1.dp, palette.accent.copy(alpha = 0.45f), RoundedCornerShape(SpatialTokens.CardRadius))
            .padding(horizontal = 20.dp, vertical = 16.dp),
        verticalArrangement = Arrangement.spacedBy(10.dp),
    ) {
        Row(
            modifier = Modifier.fillMaxWidth(),
            verticalAlignment = Alignment.CenterVertically,
            horizontalArrangement = Arrangement.spacedBy(10.dp),
        ) {
            Text(
                text = stringResource(R.string.spacepro_memory_spacemd_title_fmt, track.name),
                style = spatialSubtitleStyle(),
                color = PicoTheme.colorScheme.labelPrimary,
                maxLines = 1,
                overflow = TextOverflow.Ellipsis,
                modifier = Modifier.weight(1f),
            )
            if (isDirty) {
                MemoryBadgePill(
                    text = stringResource(R.string.spacepro_memory_unsaved_badge),
                    containerColor = palette.selectedSurface,
                    contentColor = palette.strongAccentInk,
                )
            } else if (syncedHasDoc && !showConflictBanner) {
                MemoryActionPill(
                    label = stringResource(R.string.spacepro_workbench_refresh),
                    onClick = onReload,
                    enabled = !controlsBusy && !loading,
                    tone = MemoryPillTone.Neutral,
                    compact = true,
                )
            }
        }

        if (remoteSelectionChanged) {
            Column(
                modifier = Modifier
                    .fillMaxWidth()
                    .clip(RoundedCornerShape(SpatialTokens.ControlRadius))
                    .background(palette.dangerContainer)
                    .border(1.dp, palette.dangerAccent.copy(alpha = 0.45f), RoundedCornerShape(SpatialTokens.ControlRadius))
                    .padding(horizontal = 14.dp, vertical = 12.dp),
                verticalArrangement = Arrangement.spacedBy(8.dp),
            ) {
                Text(
                    text = stringResource(R.string.spacepro_memory_spacemd_selection_changed_banner),
                    style = spatialMetaStyle().copy(fontWeight = FontWeight.SemiBold),
                    color = if (palette.isDark) Color(0xFFFFB4AE) else palette.dangerAccent,
                )
                MemoryActionPill(
                    label = stringResource(R.string.spacepro_memory_spacemd_selection_discard_cta),
                    onClick = onDiscardRemoteSelectionDraft,
                    enabled = !controlsBusy,
                    tone = MemoryPillTone.DangerSolid,
                    compact = true,
                )
            }
        }

        if (showConflictBanner) {
            Column(
                modifier = Modifier
                    .fillMaxWidth()
                    .clip(RoundedCornerShape(SpatialTokens.ControlRadius))
                    .background(palette.dangerContainer)
                    .border(1.dp, palette.dangerAccent.copy(alpha = 0.45f), RoundedCornerShape(SpatialTokens.ControlRadius))
                    .padding(horizontal = 14.dp, vertical = 12.dp),
                verticalArrangement = Arrangement.spacedBy(8.dp),
            ) {
                Text(
                    text = stringResource(R.string.spacepro_memory_spacemd_conflict_banner),
                    style = spatialMetaStyle().copy(fontWeight = FontWeight.SemiBold),
                    color = if (palette.isDark) Color(0xFFFFB4AE) else palette.dangerAccent,
                )
                if (confirmingReload && isDirty) {
                    MemoryDestructiveConfirmRow(
                        prompt = stringResource(R.string.spacepro_memory_spacemd_reload_confirm),
                        confirmLabel = stringResource(R.string.spacepro_memory_spacemd_reload_confirm_cta),
                        busy = controlsBusy || loading,
                        onConfirm = {
                            confirmingReload = false
                            onReload()
                        },
                        onCancel = { confirmingReload = false },
                    )
                } else {
                    MemoryActionPill(
                        label = stringResource(R.string.spacepro_memory_spacemd_reload_cta),
                        onClick = {
                            if (isDirty) confirmingReload = true else onReload()
                        },
                        enabled = !controlsBusy && !loading,
                        tone = MemoryPillTone.Primary,
                        compact = true,
                    )
                }
            }
        }

        if (loading && !syncedHasDoc) {
            Text(
                text = stringResource(R.string.spacepro_memory_spacemd_loading),
                style = spatialMetaStyle(),
                color = PicoTheme.colorScheme.labelSecondary,
            )
            return
        }

        if (error != null) {
            val errRes = when (error) {
                SpaceMdError.Offline -> R.string.spacepro_memory_err_spacemd_offline
                SpaceMdError.Missing -> R.string.spacepro_memory_err_spacemd_missing
                SpaceMdError.Stale -> R.string.spacepro_memory_err_spacemd_conflict
                SpaceMdError.Managed -> R.string.spacepro_memory_err_managed_block
                SpaceMdError.Other -> R.string.spacepro_memory_err_failed
            }
            if (!showConflictBanner || error != SpaceMdError.Stale) {
                Row(
                    modifier = Modifier.fillMaxWidth(),
                    verticalAlignment = Alignment.CenterVertically,
                    horizontalArrangement = Arrangement.spacedBy(10.dp),
                ) {
                    Text(
                        text = stringResource(errRes),
                        style = spatialMetaStyle(),
                        color = if (palette.isDark) Color(0xFFFFB4AE) else palette.dangerAccent,
                        modifier = Modifier.weight(1f),
                    )
                    MemoryActionPill(
                        label = stringResource(R.string.spacepro_retry),
                        onClick = {
                            if (isDirty) confirmingReload = true else onReload()
                        },
                        enabled = !controlsBusy && !loading,
                        tone = MemoryPillTone.Neutral,
                        compact = true,
                    )
                }
            }
            if (!syncedHasDoc) return
        }

        if (!syncedHasDoc) {
            Row(
                modifier = Modifier.fillMaxWidth(),
                verticalAlignment = Alignment.CenterVertically,
                horizontalArrangement = Arrangement.spacedBy(10.dp),
            ) {
                Text(
                    text = stringResource(R.string.spacepro_memory_spacemd_unavailable),
                    style = spatialMetaStyle(),
                    color = PicoTheme.colorScheme.labelSecondary,
                    modifier = Modifier.weight(1f),
                )
                MemoryActionPill(
                    label = stringResource(R.string.spacepro_retry),
                    onClick = onReload,
                    enabled = !controlsBusy && !loading,
                    tone = MemoryPillTone.Neutral,
                    compact = true,
                )
            }
            return
        }

        syncedFields.parts.forEachIndexed { idx, part ->
            when (part) {
                is SpaceMdPart.Human -> {
                    if (idx in syncedFields.editable) {
                        MemoryInlineTextField(
                            value = edits[idx] ?: part.text,
                            onValueChange = { edits[idx] = it },
                            placeholder = stringResource(R.string.spacepro_memory_spacemd_human_placeholder),
                            enabled = !controlsBusy && !loading,
                            singleLine = false,
                            minLines = 4,
                        )
                    }
                }
                is SpaceMdPart.Managed -> {
                    Column(
                        modifier = Modifier
                            .fillMaxWidth()
                            .clip(RoundedCornerShape(SpatialTokens.ControlRadius))
                            .background(palette.controlFill)
                            .border(1.dp, palette.subtleBorder, RoundedCornerShape(SpatialTokens.ControlRadius))
                            .padding(horizontal = 14.dp, vertical = 10.dp),
                        verticalArrangement = Arrangement.spacedBy(6.dp),
                    ) {
                        Text(
                            text = stringResource(
                                R.string.spacepro_memory_spacemd_managed_label_fmt,
                                localizedManagedBlockName(part.name),
                            ),
                            style = spatialMetaStyle().copy(fontWeight = FontWeight.SemiBold),
                            color = palette.strongAccentInk,
                        )
                        Text(
                            text = part.body.trim().ifEmpty { "—" },
                            style = spatialMetaStyle(),
                            color = PicoTheme.colorScheme.labelSecondary,
                        )
                    }
                }
            }
        }

        Row(
            horizontalArrangement = Arrangement.spacedBy(10.dp),
            verticalAlignment = Alignment.CenterVertically,
        ) {
            MemoryActionPill(
                label = stringResource(R.string.spacepro_memory_spacemd_save_cta),
                onClick = { onSave(syncedDigest, syncedContent, edits.toMap()) },
                enabled = !controlsBusy && !loading && !remoteSelectionChanged && isDirty,
                tone = MemoryPillTone.Primary,
            )
            if (isDirty) {
                MemoryActionPill(
                    label = stringResource(R.string.spacepro_memory_reset),
                    onClick = {
                        syncedFields.editable.forEach { idx ->
                            val original = (syncedFields.parts.getOrNull(idx) as? SpaceMdPart.Human)?.text.orEmpty()
                            edits[idx] = original
                        }
                    },
                    enabled = !controlsBusy && !loading,
                    tone = MemoryPillTone.Neutral,
                )
            }
        }
    }
}

@Composable
private fun localizedMemoryCategoryLabel(raw: String): String = when (raw.trim().lowercase(Locale.ROOT)) {
    "user" -> stringResource(R.string.spacepro_memory_cat_user)
    "feedback" -> stringResource(R.string.spacepro_memory_cat_feedback)
    "project" -> stringResource(R.string.spacepro_memory_cat_project)
    "reference" -> stringResource(R.string.spacepro_memory_cat_reference)
    "preferences" -> stringResource(R.string.spacepro_memory_cat_preferences)
    "workflow" -> stringResource(R.string.spacepro_memory_cat_workflow)
    "communication_style" -> stringResource(R.string.spacepro_memory_cat_style)
    else -> raw
}

@Composable
private fun localizedInfoCategoryLabel(raw: String): String = when (raw.trim().lowercase(Locale.ROOT)) {
    "health" -> stringResource(R.string.spacepro_memory_info_cat_health)
    "finance" -> stringResource(R.string.spacepro_memory_info_cat_finance)
    "relationships" -> stringResource(R.string.spacepro_memory_info_cat_relationships)
    "emotion" -> stringResource(R.string.spacepro_memory_info_cat_emotion)
    "legal_id" -> stringResource(R.string.spacepro_memory_info_cat_legal_id)
    else -> raw
}

@Composable
private fun localizedManagedBlockName(raw: String): String = when (raw.trim().lowercase(Locale.ROOT)) {
    "state" -> stringResource(R.string.spacepro_memory_managed_block_state)
    else -> raw
}
