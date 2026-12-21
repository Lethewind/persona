package persona.spacepro.ui

import android.content.ClipData
import android.content.ClipboardManager
import android.content.Context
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
import androidx.compose.ui.graphics.SolidColor
import androidx.compose.ui.platform.LocalContext
import androidx.compose.ui.res.stringResource
import androidx.compose.ui.semantics.contentDescription
import androidx.compose.ui.semantics.semantics
import androidx.compose.ui.semantics.stateDescription
import androidx.compose.ui.text.font.FontFamily
import androidx.compose.ui.text.font.FontWeight
import androidx.compose.ui.text.input.ImeAction
import androidx.compose.ui.text.style.TextOverflow
import androidx.compose.ui.unit.dp
import com.pico.spatial.ui.design.Button
import com.pico.spatial.ui.design.ButtonDefaults
import com.pico.spatial.ui.design.PicoTheme
import com.pico.spatial.ui.design.Text
import kotlinx.coroutines.delay
import persona.core.contracts.Session
import persona.core.contracts.SessionKey
import persona.core.domain.ShareRedact
import persona.core.contracts.api.KnowledgeChatInboxItem
import persona.core.contracts.api.KnowledgeChatInboxStatus
import persona.core.contracts.api.KnowledgeChatInboxTier
import persona.core.contracts.api.KnowledgeEntry
import persona.core.contracts.api.KnowledgeKind
import persona.core.contracts.api.KnowledgeMatch
import persona.core.contracts.api.KnowledgeMilestone
import persona.core.contracts.api.KnowledgeMilestoneEdit
import persona.core.contracts.api.KnowledgeMilestoneState
import persona.core.contracts.api.KnowledgeProjectTree
import persona.core.contracts.api.ProjectLesson
import persona.core.contracts.api.ProjectLessonKind
import persona.spacepro.R
import persona.spacepro.state.SpatialKnowledgeEditDraft
import persona.spacepro.state.SpatialKnowledgeFeedback
import persona.spacepro.state.SpatialKnowledgeMetaSnapshot
import persona.spacepro.state.SpatialKnowledgeNoticeKind
import persona.spacepro.state.SpatialKnowledgeState
import persona.spacepro.state.SpatialKnowledgeWriteModel

/** Callbacks for Wave 32 Writable Knowledge Workbench & Project Lessons. */
@Immutable
data class KnowledgeWorkbenchCallbacks(
    val onSelectKind: (KnowledgeKind) -> Unit = {},
    val onSelectTag: (String?) -> Unit = {},
    val onRefresh: () -> Unit = {},
    val onSearchQueryChange: (String) -> Unit = {},
    val onOpenEntry: (KnowledgeKind, String, String?) -> Unit = { _, _, _ -> },
    val onCloseEntry: () -> Unit = {},
    val onDismissFeedback: () -> Unit = {},
    val onDismissLessonConflictDraft: () -> Unit = {},
    val onSaveEntryMetadata: (KnowledgeKind, String, SpatialKnowledgeEditDraft) -> Unit = { _, _, _ -> },
    val onMutateMilestone: (String, KnowledgeMilestoneEdit) -> Unit = { _, _ -> },
    val onUndoTreeEdit: (String) -> Unit = {},
    val onRemoveLink: (KnowledgeKind, String, KnowledgeKind, String, Boolean) -> Unit = { _, _, _, _, _ -> },
    val onRestoreLink: (KnowledgeKind, String, KnowledgeKind, String) -> Unit = { _, _, _, _ -> },
    val onReloadLessons: (String) -> Unit = {},
    val onEditLesson: (String, String, String) -> Unit = { _, _, _ -> },
    val onDeleteLesson: (String, String) -> Unit = { _, _ -> },
    val onSetTopicsCuration: (Boolean) -> Unit = {},
    val onOpenAgentSession: (SessionKey) -> Unit = {},
    val assistantMemory: AssistantMemoryActions = AssistantMemoryActions(),
)

@Composable
internal fun SpatialKnowledgeFeedbackBanner(
    feedback: SpatialKnowledgeFeedback,
    canUndo: Boolean,
    undoBusy: Boolean,
    onUndo: () -> Unit,
    onDismiss: () -> Unit,
) {
    val palette = LocalSpatialPalette.current
    val headline = when (feedback.noticeKind) {
        SpatialKnowledgeNoticeKind.EntrySaved -> stringResource(R.string.spacepro_knowledge_notice_saved)
        SpatialKnowledgeNoticeKind.MilestoneSaved -> stringResource(R.string.spacepro_knowledge_notice_milestone_saved)
        SpatialKnowledgeNoticeKind.MilestoneRemoved -> stringResource(R.string.spacepro_knowledge_notice_milestone_removed)
        SpatialKnowledgeNoticeKind.TreeUndone -> stringResource(R.string.spacepro_knowledge_notice_undone)
        SpatialKnowledgeNoticeKind.LinkRemoved -> stringResource(R.string.spacepro_knowledge_notice_link_removed)
        SpatialKnowledgeNoticeKind.LinkRestored -> stringResource(R.string.spacepro_knowledge_notice_link_restored)
        SpatialKnowledgeNoticeKind.LessonUpdated -> stringResource(R.string.spacepro_knowledge_notice_lesson_updated)
        SpatialKnowledgeNoticeKind.LessonDeleted -> stringResource(R.string.spacepro_knowledge_notice_lesson_deleted)
        SpatialKnowledgeNoticeKind.LessonConflict -> stringResource(R.string.spacepro_knowledge_notice_lesson_conflict)
        SpatialKnowledgeNoticeKind.TopicsCurationUpdated -> stringResource(R.string.spacepro_knowledge_notice_curation_updated)
        SpatialKnowledgeNoticeKind.InvalidTargetDate -> stringResource(R.string.spacepro_knowledge_err_target_date)
        SpatialKnowledgeNoticeKind.LessonTooLong -> stringResource(
            R.string.spacepro_knowledge_err_lesson_too_long,
            SpatialKnowledgeWriteModel.MAX_LESSON_RUNES,
        )
        null -> stringResource(R.string.spacepro_knowledge_err_failed)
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
        Column(modifier = Modifier.weight(1f), verticalArrangement = Arrangement.spacedBy(2.dp)) {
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
                    maxLines = 3,
                    overflow = TextOverflow.Ellipsis,
                )
            }
        }
        if (canUndo) {
            SpatialGitPillButton(
                label = stringResource(R.string.spacepro_knowledge_undo_cta),
                onClick = onUndo,
                enabled = !undoBusy,
                tone = SpatialGitButtonTone.Primary,
            )
        }
        SpatialGitPillButton(
            label = stringResource(R.string.spacepro_close),
            onClick = onDismiss,
        )
    }
}

@Composable
internal fun SpatialKnowledgeTopicsCurationCard(
    enabled: Boolean,
    toggling: Boolean,
    onToggle: (Boolean) -> Unit,
) {
    val palette = LocalSpatialPalette.current
    Row(
        modifier = Modifier
            .fillMaxWidth()
            .readingSurface(fill = palette.readingInset)
            .border(1.dp, palette.subtleBorder, RoundedCornerShape(SpatialTokens.CardRadius))
            .padding(horizontal = 16.dp, vertical = 12.dp),
        verticalAlignment = Alignment.CenterVertically,
        horizontalArrangement = Arrangement.spacedBy(SpatialTokens.GapCozy),
    ) {
        Column(modifier = Modifier.weight(1f), verticalArrangement = Arrangement.spacedBy(2.dp)) {
            Text(
                text = stringResource(R.string.spacepro_knowledge_topics_curation_title),
                style = spatialMetaStyle().copy(fontWeight = FontWeight.SemiBold),
                color = palette.primaryInk,
            )
            Text(
                text = stringResource(R.string.spacepro_knowledge_topics_curation_subtitle),
                style = spatialMetaStyle(),
                color = palette.secondaryInk,
                maxLines = 2,
                overflow = TextOverflow.Ellipsis,
            )
        }
        SpatialWorktreeSwitchPill(
            label = stringResource(if (enabled) R.string.spacepro_state_on else R.string.spacepro_state_off),
            checked = enabled,
            onCheckedChange = onToggle,
            enabled = !toggling,
        )
    }
}

@OptIn(ExperimentalLayoutApi::class)
@Composable
internal fun SpatialKnowledgeMetadataEditorCard(
    entryKey: String,
    kind: KnowledgeKind,
    baseline: SpatialKnowledgeMetaSnapshot,
    saving: Boolean,
    saveEpoch: Long,
    onSave: (SpatialKnowledgeEditDraft) -> Unit,
    onClose: () -> Unit,
) {
    val palette = LocalSpatialPalette.current
    var importance by rememberSaveable(entryKey) { mutableStateOf(baseline.importance) }
    var status by rememberSaveable(entryKey) { mutableStateOf(baseline.status) }
    var projectKind by rememberSaveable(entryKey) { mutableStateOf(baseline.projectKind) }
    var name by rememberSaveable(entryKey) { mutableStateOf(baseline.name) }
    var note by rememberSaveable(entryKey) { mutableStateOf(baseline.note) }
    var pinned by rememberSaveable(entryKey) { mutableStateOf(baseline.pinned) }
    var tags by remember(entryKey) { mutableStateOf(baseline.tags) }
    var tagInput by rememberSaveable(entryKey) { mutableStateOf("") }
    var aliases by remember(entryKey) { mutableStateOf(baseline.aliases) }
    var aliasInput by rememberSaveable(entryKey) { mutableStateOf("") }
    var lastObservedSaveEpoch by rememberSaveable(entryKey) { mutableStateOf(saveEpoch) }

    // Close only when save succeeds so failed saves never discard typed edits.
    LaunchedEffect(saveEpoch) {
        if (saveEpoch > lastObservedSaveEpoch) {
            lastObservedSaveEpoch = saveEpoch
            onClose()
        }
    }

    val draft = remember(importance, status, projectKind, name, note, pinned, tags, aliases) {
        SpatialKnowledgeEditDraft(
            importance = importance,
            status = status,
            projectKind = projectKind,
            name = name,
            note = note,
            pinned = pinned,
            tags = tags,
            aliases = aliases,
        )
    }
    val hasChanges = remember(kind, baseline, draft) {
        SpatialKnowledgeWriteModel.buildMetadataUpdate(kind, baseline, draft) != null
    }

    Column(
        modifier = Modifier
            .fillMaxWidth()
            .readingSurface(fill = palette.cardSurface)
            .border(1.dp, palette.subtleBorder, RoundedCornerShape(SpatialTokens.CardRadius))
            .padding(16.dp),
        verticalArrangement = Arrangement.spacedBy(SpatialTokens.GapCozy),
    ) {
        FlowRow(
            modifier = Modifier.fillMaxWidth(),
            horizontalArrangement = Arrangement.spacedBy(SpatialTokens.GapCozy),
            verticalArrangement = Arrangement.spacedBy(SpatialTokens.GapCozy),
        ) {
            Text(
                text = stringResource(R.string.spacepro_knowledge_editor_title),
                style = spatialSubtitleStyle(),
                color = palette.primaryInk,
                modifier = Modifier.align(Alignment.CenterVertically),
            )
            SpatialGitPillButton(
                label = stringResource(R.string.spacepro_close),
                onClick = onClose,
                enabled = !saving,
            )
        }

        // Importance P0..P3
        Text(
            text = stringResource(R.string.spacepro_knowledge_importance_label),
            style = spatialMetaStyle().copy(fontWeight = FontWeight.SemiBold),
            color = palette.secondaryInk,
        )
        FlowRow(
            horizontalArrangement = Arrangement.spacedBy(8.dp),
            verticalArrangement = Arrangement.spacedBy(8.dp),
        ) {
            SpatialKnowledgeWriteModel.ImportanceLevels.forEach { level ->
                val selected = importance == level
                SpatialGitPillButton(
                    label = level,
                    onClick = { importance = level },
                    enabled = !saving,
                    tone = if (selected) SpatialGitButtonTone.Primary else SpatialGitButtonTone.Neutral,
                    selected = selected,
                )
            }
        }

        // Project status & project_kind
        if (SpatialKnowledgeWriteModel.supportsProjectFields(kind)) {
            Text(
                text = stringResource(R.string.spacepro_knowledge_status_label),
                style = spatialMetaStyle().copy(fontWeight = FontWeight.SemiBold),
                color = palette.secondaryInk,
            )
            FlowRow(
                horizontalArrangement = Arrangement.spacedBy(8.dp),
                verticalArrangement = Arrangement.spacedBy(8.dp),
            ) {
                SpatialKnowledgeWriteModel.ProjectStatuses.forEach { st ->
                    val selected = status == st
                    SpatialGitPillButton(
                        label = localizedProjectStatus(st),
                        onClick = { status = st },
                        enabled = !saving,
                        tone = if (selected) SpatialGitButtonTone.Primary else SpatialGitButtonTone.Neutral,
                        selected = selected,
                    )
                }
            }
            Text(
                text = stringResource(R.string.spacepro_knowledge_project_kind_label),
                style = spatialMetaStyle().copy(fontWeight = FontWeight.SemiBold),
                color = palette.secondaryInk,
            )
            FlowRow(
                horizontalArrangement = Arrangement.spacedBy(8.dp),
                verticalArrangement = Arrangement.spacedBy(8.dp),
            ) {
                SpatialKnowledgeWriteModel.ProjectKinds.forEach { pk ->
                    val selected = projectKind == pk
                    SpatialGitPillButton(
                        label = stringResource(
                            if (pk == "short") R.string.spacepro_knowledge_project_kind_short
                            else R.string.spacepro_knowledge_project_kind_long,
                        ),
                        onClick = { projectKind = pk },
                        enabled = !saving,
                        tone = if (selected) SpatialGitButtonTone.Primary else SpatialGitButtonTone.Neutral,
                        selected = selected,
                    )
                }
            }
        }

        if (SpatialKnowledgeWriteModel.supportsName(kind)) {
            SpatialKnowledgeTextInput(
                value = name,
                onValueChange = { name = it },
                placeholder = stringResource(R.string.spacepro_knowledge_name_placeholder),
                enabled = !saving,
            )
        }

        if (SpatialKnowledgeWriteModel.supportsNote(kind)) {
            SpatialKnowledgeTextInput(
                value = note,
                onValueChange = { note = it },
                placeholder = stringResource(R.string.spacepro_knowledge_note_placeholder),
                enabled = !saving,
            )
        }

        // Pinned confirmed facts (multiline + explicit empty-string clear)
        Row(
            modifier = Modifier.fillMaxWidth(),
            verticalAlignment = Alignment.CenterVertically,
            horizontalArrangement = Arrangement.spacedBy(SpatialTokens.GapCozy),
        ) {
            Text(
                text = stringResource(R.string.spacepro_knowledge_pinned_label),
                style = spatialMetaStyle().copy(fontWeight = FontWeight.SemiBold),
                color = palette.secondaryInk,
                modifier = Modifier.weight(1f),
            )
            if (pinned.isNotBlank()) {
                SpatialGitPillButton(
                    label = stringResource(R.string.spacepro_knowledge_clear_pinned),
                    onClick = { pinned = "" },
                    enabled = !saving,
                    tone = SpatialGitButtonTone.DangerSubtle,
                )
            }
        }
        SpatialKnowledgeTextInput(
            value = pinned,
            onValueChange = { pinned = it },
            placeholder = stringResource(R.string.spacepro_knowledge_pinned_placeholder),
            enabled = !saving,
            multiline = true,
        )

        // Tags
        Text(
            text = stringResource(R.string.spacepro_knowledge_tags_label),
            style = spatialMetaStyle().copy(fontWeight = FontWeight.SemiBold),
            color = palette.secondaryInk,
        )
        if (tags.isNotEmpty()) {
            FlowRow(
                horizontalArrangement = Arrangement.spacedBy(8.dp),
                verticalArrangement = Arrangement.spacedBy(8.dp),
            ) {
                tags.forEach { tag ->
                    val removeDesc = stringResource(R.string.spacepro_knowledge_remove_chip_cd, "#$tag")
                    SpatialGitPillButton(
                        label = "#$tag ×",
                        onClick = { tags = tags.filterNot { it.equals(tag, ignoreCase = true) } },
                        enabled = !saving,
                        modifier = Modifier.semantics { contentDescription = removeDesc },
                    )
                }
            }
        }
        Row(
            modifier = Modifier.fillMaxWidth(),
            verticalAlignment = Alignment.CenterVertically,
            horizontalArrangement = Arrangement.spacedBy(SpatialTokens.GapCozy),
        ) {
            SpatialKnowledgeTextInput(
                value = tagInput,
                onValueChange = { tagInput = it },
                placeholder = stringResource(R.string.spacepro_knowledge_tag_add_placeholder),
                enabled = !saving,
                modifier = Modifier.weight(1f),
            )
            SpatialGitPillButton(
                label = stringResource(R.string.spacepro_knowledge_add_cta),
                onClick = {
                    val parsed = SpatialKnowledgeWriteModel.parseTagInput(tagInput)
                    if (parsed.isNotEmpty()) {
                        tags = SpatialKnowledgeWriteModel.normalizeTags(tags + parsed)
                        tagInput = ""
                    }
                },
                enabled = !saving && tagInput.trim().isNotEmpty(),
            )
        }

        // Aliases (Projects & Topics only)
        if (SpatialKnowledgeWriteModel.supportsAliases(kind)) {
            Text(
                text = stringResource(R.string.spacepro_knowledge_aliases_label),
                style = spatialMetaStyle().copy(fontWeight = FontWeight.SemiBold),
                color = palette.secondaryInk,
            )
            if (aliases.isNotEmpty()) {
                FlowRow(
                    horizontalArrangement = Arrangement.spacedBy(8.dp),
                    verticalArrangement = Arrangement.spacedBy(8.dp),
                ) {
                    aliases.forEach { alias ->
                        val removeDesc = stringResource(R.string.spacepro_knowledge_remove_chip_cd, alias)
                        SpatialGitPillButton(
                            label = "$alias ×",
                            onClick = { aliases = aliases.filterNot { it.equals(alias, ignoreCase = true) } },
                            enabled = !saving,
                            modifier = Modifier.semantics { contentDescription = removeDesc },
                        )
                    }
                }
            }
            Row(
                modifier = Modifier.fillMaxWidth(),
                verticalAlignment = Alignment.CenterVertically,
                horizontalArrangement = Arrangement.spacedBy(SpatialTokens.GapCozy),
            ) {
                SpatialKnowledgeTextInput(
                    value = aliasInput,
                    onValueChange = { aliasInput = it },
                    placeholder = stringResource(R.string.spacepro_knowledge_alias_add_placeholder),
                    enabled = !saving,
                    modifier = Modifier.weight(1f),
                )
                SpatialGitPillButton(
                    label = stringResource(R.string.spacepro_knowledge_add_cta),
                    onClick = {
                        val added = SpatialKnowledgeWriteModel.normalizeAliases(aliasInput.split(',', '，', '\n'))
                        if (added.isNotEmpty()) {
                            aliases = SpatialKnowledgeWriteModel.normalizeAliases(aliases + added)
                            aliasInput = ""
                        }
                    },
                    enabled = !saving && aliasInput.trim().isNotEmpty(),
                )
            }
        }

        Row(
            modifier = Modifier.fillMaxWidth(),
            horizontalArrangement = Arrangement.spacedBy(SpatialTokens.GapCozy),
        ) {
            SpatialGitPillButton(
                label = stringResource(R.string.spacepro_cancel),
                onClick = onClose,
                enabled = !saving,
            )
            SpatialGitPillButton(
                label = stringResource(
                    if (saving) R.string.spacepro_knowledge_saving else R.string.spacepro_knowledge_save_cta,
                ),
                onClick = { onSave(draft) },
                enabled = !saving && hasChanges,
                tone = SpatialGitButtonTone.Primary,
            )
        }
    }
}

@Composable
internal fun SpatialKnowledgeMatchesCard(
    matches: List<KnowledgeMatch>,
) {
    val palette = LocalSpatialPalette.current
    Column(
        modifier = Modifier
            .fillMaxWidth()
            .readingSurface(fill = palette.readingInset)
            .border(1.dp, palette.accent.copy(alpha = 0.35f), RoundedCornerShape(SpatialTokens.CardRadius))
            .padding(16.dp),
        verticalArrangement = Arrangement.spacedBy(10.dp),
    ) {
        Text(
            text = stringResource(R.string.spacepro_knowledge_matches_title),
            style = spatialMetaStyle().copy(fontWeight = FontWeight.SemiBold),
            color = palette.accent,
        )
        matches.take(5).forEach { m ->
            Column(verticalArrangement = Arrangement.spacedBy(2.dp)) {
                val loc = listOfNotNull(m.path.takeIf(String::isNotBlank), m.day?.takeIf(String::isNotBlank))
                    .joinToString(" · ")
                if (loc.isNotEmpty()) {
                    Text(
                        text = loc,
                        style = spatialMetaStyle().copy(fontFamily = FontFamily.Monospace),
                        color = palette.secondaryInk,
                        maxLines = 1,
                        overflow = TextOverflow.Ellipsis,
                    )
                }
                m.before.orEmpty().takeLast(1).forEach { line ->
                    Text(text = line, style = spatialMetaStyle(), color = palette.tertiaryInk, maxLines = 2)
                }
                Text(
                    text = m.line,
                    style = spatialBodyStyle(),
                    color = palette.primaryInk,
                    maxLines = 3,
                    overflow = TextOverflow.Ellipsis,
                )
                m.after.orEmpty().take(1).forEach { line ->
                    Text(text = line, style = spatialMetaStyle(), color = palette.tertiaryInk, maxLines = 2)
                }
            }
        }
    }
}

@Composable
internal fun SpatialKnowledgeProjectAgentsCard(
    agents: List<Session>,
    onOpenAgentSession: (SessionKey) -> Unit,
) {
    val palette = LocalSpatialPalette.current
    Column(
        modifier = Modifier
            .fillMaxWidth()
            .readingSurface(fill = palette.readingInset)
            .border(1.dp, palette.subtleBorder, RoundedCornerShape(SpatialTokens.CardRadius))
            .padding(16.dp),
        verticalArrangement = Arrangement.spacedBy(10.dp),
    ) {
        Text(
            text = stringResource(R.string.spacepro_knowledge_project_agents_title),
            style = spatialMetaStyle().copy(fontWeight = FontWeight.SemiBold),
            color = palette.accent,
        )
        agents.take(6).forEach { session ->
            Row(
                modifier = Modifier.fillMaxWidth(),
                verticalAlignment = Alignment.CenterVertically,
                horizontalArrangement = Arrangement.spacedBy(SpatialTokens.GapCozy),
            ) {
                Column(modifier = Modifier.weight(1f), verticalArrangement = Arrangement.spacedBy(2.dp)) {
                    Text(
                        text = session.title.ifBlank { session.sessionId },
                        style = spatialBodyStyle().copy(fontWeight = FontWeight.SemiBold),
                        color = palette.primaryInk,
                        maxLines = 1,
                        overflow = TextOverflow.Ellipsis,
                    )
                    if (!session.cwd.isNullOrBlank()) {
                        Text(
                            text = session.cwd.orEmpty(),
                            style = spatialMetaStyle().copy(fontFamily = FontFamily.Monospace),
                            color = palette.secondaryInk,
                            maxLines = 1,
                            overflow = TextOverflow.Ellipsis,
                        )
                    }
                }
                SpatialGitPillButton(
                    label = stringResource(R.string.spacepro_knowledge_open_session_cta),
                    onClick = { onOpenAgentSession(session.key) },
                    tone = SpatialGitButtonTone.Primary,
                )
            }
        }
    }
}

@OptIn(ExperimentalLayoutApi::class)
@Composable
internal fun SpatialKnowledgeChatInboxCard(
    items: List<KnowledgeChatInboxItem>,
) {
    val palette = LocalSpatialPalette.current
    Column(
        modifier = Modifier
            .fillMaxWidth()
            .readingSurface(fill = palette.readingInset)
            .border(1.dp, palette.subtleBorder, RoundedCornerShape(SpatialTokens.CardRadius))
            .padding(16.dp),
        verticalArrangement = Arrangement.spacedBy(10.dp),
    ) {
        Text(
            text = stringResource(R.string.spacepro_knowledge_chat_inbox_title),
            style = spatialMetaStyle().copy(fontWeight = FontWeight.SemiBold),
            color = palette.accent,
        )
        items.take(6).forEach { item ->
            Column(
                modifier = Modifier
                    .fillMaxWidth()
                    .clip(RoundedCornerShape(SpatialTokens.ControlRadius))
                    .background(palette.cardSurface)
                    .border(1.dp, palette.subtleBorder, RoundedCornerShape(SpatialTokens.ControlRadius))
                    .padding(12.dp),
                verticalArrangement = Arrangement.spacedBy(6.dp),
            ) {
                FlowRow(
                    horizontalArrangement = Arrangement.spacedBy(8.dp),
                    verticalArrangement = Arrangement.spacedBy(6.dp),
                ) {
                    Text(
                        text = item.title.ifBlank { item.id },
                        style = spatialBodyStyle().copy(fontWeight = FontWeight.SemiBold),
                        color = palette.primaryInk,
                        maxLines = 1,
                        overflow = TextOverflow.Ellipsis,
                    )
                    item.tier?.takeIf { it != KnowledgeChatInboxTier.Unknown }?.let { tier ->
                        WorkbenchTag(
                            label = tier.wire.uppercase(),
                            accent = if (tier == KnowledgeChatInboxTier.Action) palette.needsYouText else palette.accent,
                        )
                    }
                    item.status?.takeIf { it != KnowledgeChatInboxStatus.Unknown }?.let { st ->
                        WorkbenchTag(label = st.wire, accent = palette.secondaryInk)
                    }
                }
                val body = item.summary?.takeIf(String::isNotBlank) ?: item.preview?.takeIf(String::isNotBlank)
                if (!body.isNullOrBlank()) {
                    Text(
                        text = body,
                        style = spatialMetaStyle(),
                        color = palette.secondaryInk,
                        maxLines = 2,
                        overflow = TextOverflow.Ellipsis,
                    )
                }
                item.messages.orEmpty().takeLast(2).forEach { msg ->
                    Text(
                        text = msg.line,
                        style = spatialMetaStyle(),
                        color = palette.tertiaryInk,
                        maxLines = 2,
                        overflow = TextOverflow.Ellipsis,
                    )
                }
            }
        }
    }
}

@OptIn(ExperimentalLayoutApi::class)
@Composable
internal fun SpatialKnowledgeProjectTreeCard(
    projectId: String,
    tree: KnowledgeProjectTree?,
    saving: Boolean,
    milestoneSaveEpoch: Long,
    hasUndo: Boolean,
    onOpenProject: (String) -> Unit,
    onMutateMilestone: (KnowledgeMilestoneEdit) -> Unit,
    onUndo: () -> Unit,
) {
    val palette = LocalSpatialPalette.current
    var addOpen by rememberSaveable(projectId) { mutableStateOf(false) }
    var newTitle by rememberSaveable(projectId) { mutableStateOf("") }
    var newTarget by rememberSaveable(projectId) { mutableStateOf("") }
    var newStateName by rememberSaveable(projectId) { mutableStateOf(KnowledgeMilestoneState.Open.wire) }
    var editingId by rememberSaveable(projectId) { mutableStateOf<String?>(null) }
    var editTitle by rememberSaveable(projectId) { mutableStateOf("") }
    var editTarget by rememberSaveable(projectId) { mutableStateOf("") }
    var editStateName by rememberSaveable(projectId) { mutableStateOf(KnowledgeMilestoneState.Open.wire) }
    var confirmingRemoveId by rememberSaveable(projectId) { mutableStateOf<String?>(null) }
    var lastObservedEpoch by rememberSaveable(projectId) { mutableStateOf(milestoneSaveEpoch) }

    LaunchedEffect(milestoneSaveEpoch) {
        if (milestoneSaveEpoch > lastObservedEpoch) {
            lastObservedEpoch = milestoneSaveEpoch
            addOpen = false
            newTitle = ""
            newTarget = ""
            newStateName = KnowledgeMilestoneState.Open.wire
            editingId = null
            confirmingRemoveId = null
        }
    }

    val milestones = tree?.milestones.orEmpty()
    val parent = tree?.parent
    val children = tree?.children.orEmpty()

    Column(
        modifier = Modifier
            .fillMaxWidth()
            .readingSurface(fill = palette.readingInset)
            .border(1.dp, palette.subtleBorder, RoundedCornerShape(SpatialTokens.CardRadius))
            .padding(16.dp),
        verticalArrangement = Arrangement.spacedBy(SpatialTokens.GapCozy),
    ) {
        FlowRow(
            modifier = Modifier.fillMaxWidth(),
            horizontalArrangement = Arrangement.spacedBy(SpatialTokens.GapCozy),
            verticalArrangement = Arrangement.spacedBy(SpatialTokens.GapCozy),
        ) {
            Text(
                text = stringResource(R.string.spacepro_knowledge_tree_title),
                style = spatialSubtitleStyle(),
                color = palette.primaryInk,
                modifier = Modifier.align(Alignment.CenterVertically),
            )
            if (hasUndo) {
                SpatialGitPillButton(
                    label = stringResource(R.string.spacepro_knowledge_undo_cta),
                    onClick = onUndo,
                    enabled = !saving,
                )
            }
            SpatialGitPillButton(
                label = stringResource(R.string.spacepro_knowledge_milestone_add_cta),
                onClick = {
                    addOpen = !addOpen
                    if (addOpen) {
                        editingId = null
                        confirmingRemoveId = null
                    }
                },
                enabled = !saving,
                tone = if (addOpen) SpatialGitButtonTone.Primary else SpatialGitButtonTone.Neutral,
                selected = addOpen,
            )
        }

        // Ancestor / parent navigation
        if (parent != null && parent.id.isNotBlank()) {
            FlowRow(
                horizontalArrangement = Arrangement.spacedBy(8.dp),
                verticalArrangement = Arrangement.spacedBy(8.dp),
            ) {
                WorkbenchTag(
                    label = stringResource(R.string.spacepro_knowledge_tree_parent),
                    accent = palette.secondaryInk,
                )
                SpatialGitPillButton(
                    label = parent.name?.ifBlank { null } ?: parent.id,
                    onClick = { onOpenProject(parent.id) },
                )
            }
        }
        if (children.isNotEmpty()) {
            FlowRow(
                horizontalArrangement = Arrangement.spacedBy(8.dp),
                verticalArrangement = Arrangement.spacedBy(8.dp),
            ) {
                WorkbenchTag(
                    label = stringResource(R.string.spacepro_knowledge_tree_children),
                    accent = palette.secondaryInk,
                )
                children.take(6).forEach { child ->
                    if (child.id.isNotBlank()) {
                        SpatialGitPillButton(
                            label = child.name?.ifBlank { null } ?: child.id,
                            onClick = { onOpenProject(child.id) },
                        )
                    }
                }
            }
        }

        if (addOpen) {
            val targetValid = SpatialKnowledgeWriteModel.isValidTargetDate(newTarget)
            Column(
                modifier = Modifier
                    .fillMaxWidth()
                    .clip(RoundedCornerShape(SpatialTokens.ControlRadius))
                    .background(palette.cardSurface)
                    .border(1.dp, palette.subtleBorder, RoundedCornerShape(SpatialTokens.ControlRadius))
                    .padding(14.dp),
                verticalArrangement = Arrangement.spacedBy(SpatialTokens.GapCozy),
            ) {
                SpatialKnowledgeTextInput(
                    value = newTitle,
                    onValueChange = { newTitle = it },
                    placeholder = stringResource(R.string.spacepro_knowledge_milestone_title_placeholder),
                    enabled = !saving,
                )
                SpatialKnowledgeTextInput(
                    value = newTarget,
                    onValueChange = { newTarget = it },
                    placeholder = stringResource(R.string.spacepro_knowledge_milestone_target_placeholder),
                    enabled = !saving,
                    monospace = true,
                )
                if (!targetValid) {
                    Text(
                        text = stringResource(R.string.spacepro_knowledge_err_target_date),
                        style = spatialMetaStyle(),
                        color = palette.dangerAccent,
                    )
                }
                MilestoneStatePickerRow(
                    selectedWire = newStateName,
                    enabled = !saving,
                    onSelectWire = { newStateName = it },
                )
                Row(horizontalArrangement = Arrangement.spacedBy(SpatialTokens.GapCozy)) {
                    SpatialGitPillButton(
                        label = stringResource(R.string.spacepro_cancel),
                        onClick = { addOpen = false },
                        enabled = !saving,
                    )
                    SpatialGitPillButton(
                        label = stringResource(R.string.spacepro_knowledge_milestone_save_cta),
                        onClick = {
                            onMutateMilestone(
                                KnowledgeMilestoneEdit(
                                    title = newTitle.trim(),
                                    target = newTarget.trim().ifEmpty { null },
                                    state = KnowledgeMilestoneState.fromWire(newStateName),
                                ),
                            )
                        },
                        enabled = !saving && newTitle.trim().isNotEmpty() && targetValid,
                        tone = SpatialGitButtonTone.Primary,
                    )
                }
            }
        }

        if (milestones.isEmpty()) {
            Text(
                text = stringResource(R.string.spacepro_knowledge_milestones_empty),
                style = spatialMetaStyle(),
                color = palette.secondaryInk,
            )
        } else {
            milestones.forEachIndexed { idx, ms ->
                val msId = ms.id?.takeIf(String::isNotBlank) ?: "idx-$idx"
                val isEditing = editingId == msId
                val isConfirmingRemove = confirmingRemoveId == msId
                val msState = ms.state ?: KnowledgeMilestoneState.Open
                Column(
                    modifier = Modifier
                        .fillMaxWidth()
                        .clip(RoundedCornerShape(SpatialTokens.ControlRadius))
                        .background(palette.cardSurface)
                        .border(1.dp, palette.subtleBorder, RoundedCornerShape(SpatialTokens.ControlRadius))
                        .padding(12.dp),
                    verticalArrangement = Arrangement.spacedBy(8.dp),
                ) {
                    FlowRow(
                        modifier = Modifier.fillMaxWidth(),
                        horizontalArrangement = Arrangement.spacedBy(8.dp),
                        verticalArrangement = Arrangement.spacedBy(6.dp),
                    ) {
                        Text(
                            text = ms.title?.ifBlank { null } ?: msId,
                            style = spatialBodyStyle().copy(fontWeight = FontWeight.SemiBold),
                            color = palette.primaryInk,
                        )
                        WorkbenchTag(
                            label = localizedMilestoneState(msState),
                            accent = when (msState) {
                                KnowledgeMilestoneState.Accepted -> palette.positiveText
                                KnowledgeMilestoneState.NotAccepted -> palette.dangerAccent
                                else -> palette.accent
                            },
                        )
                        ms.target?.takeIf(String::isNotBlank)?.let { target ->
                            WorkbenchTag(label = target, accent = palette.secondaryInk)
                        }
                    }

                    if (isEditing && !ms.id.isNullOrBlank()) {
                        val validEditTarget = SpatialKnowledgeWriteModel.isValidTargetDate(editTarget)
                        SpatialKnowledgeTextInput(
                            value = editTitle,
                            onValueChange = { editTitle = it },
                            placeholder = stringResource(R.string.spacepro_knowledge_milestone_title_placeholder),
                            enabled = !saving,
                        )
                        SpatialKnowledgeTextInput(
                            value = editTarget,
                            onValueChange = { editTarget = it },
                            placeholder = stringResource(R.string.spacepro_knowledge_milestone_target_placeholder),
                            enabled = !saving,
                            monospace = true,
                        )
                        if (!validEditTarget) {
                            Text(
                                text = stringResource(R.string.spacepro_knowledge_err_target_date),
                                style = spatialMetaStyle(),
                                color = palette.dangerAccent,
                            )
                        }
                        MilestoneStatePickerRow(
                            selectedWire = editStateName,
                            enabled = !saving,
                            onSelectWire = { editStateName = it },
                        )
                        Row(horizontalArrangement = Arrangement.spacedBy(SpatialTokens.GapCozy)) {
                            SpatialGitPillButton(
                                label = stringResource(R.string.spacepro_cancel),
                                onClick = { editingId = null },
                                enabled = !saving,
                            )
                            SpatialGitPillButton(
                                label = stringResource(R.string.spacepro_knowledge_milestone_save_cta),
                                onClick = {
                                    onMutateMilestone(
                                        KnowledgeMilestoneEdit(
                                            id = ms.id,
                                            title = editTitle.trim(),
                                            // Explicit "" clears the target date on server/internal/kb/project_tree.go; null omits the field.
                                            target = editTarget.trim(),
                                            state = KnowledgeMilestoneState.fromWire(editStateName),
                                        ),
                                    )
                                },
                                enabled = !saving && editTitle.trim().isNotEmpty() && validEditTarget,
                                tone = SpatialGitButtonTone.Primary,
                            )
                        }
                    } else if (isConfirmingRemove && !ms.id.isNullOrBlank()) {
                        Row(horizontalArrangement = Arrangement.spacedBy(SpatialTokens.DestructiveGap)) {
                            SpatialGitPillButton(
                                label = stringResource(R.string.spacepro_cancel),
                                onClick = { confirmingRemoveId = null },
                                enabled = !saving,
                            )
                            SpatialGitPillButton(
                                label = stringResource(R.string.spacepro_knowledge_milestone_remove_confirm),
                                onClick = {
                                    onMutateMilestone(KnowledgeMilestoneEdit(id = ms.id, remove = true))
                                },
                                enabled = !saving,
                                tone = SpatialGitButtonTone.DangerSolid,
                            )
                        }
                    } else if (!ms.id.isNullOrBlank()) {
                        Row(horizontalArrangement = Arrangement.spacedBy(SpatialTokens.GapCozy)) {
                            SpatialGitPillButton(
                                label = stringResource(R.string.spacepro_knowledge_edit_cta),
                                onClick = {
                                    editingId = msId
                                    editTitle = ms.title.orEmpty()
                                    editTarget = ms.target.orEmpty()
                                    editStateName = msState.wire
                                    confirmingRemoveId = null
                                },
                                enabled = !saving,
                            )
                            SpatialGitPillButton(
                                label = stringResource(R.string.spacepro_knowledge_milestone_remove_cta),
                                onClick = {
                                    confirmingRemoveId = msId
                                    editingId = null
                                },
                                enabled = !saving,
                                tone = SpatialGitButtonTone.DangerSubtle,
                            )
                        }
                    }
                }
            }
        }
    }
}

@OptIn(ExperimentalLayoutApi::class)
@Composable
internal fun SpatialKnowledgeProjectLessonsCard(
    projectId: String,
    knowledge: SpatialKnowledgeState,
    onReload: () -> Unit,
    onEditLesson: (lessonId: String, text: String) -> Unit,
    onDeleteLesson: (lessonId: String) -> Unit,
    onDismissConflictDraft: () -> Unit,
) {
    val palette = LocalSpatialPalette.current
    val context = LocalContext.current
    val confirmHaptic = rememberSpatialConfirmHaptic()
    val playSound = rememberSpatialAudioFeedback()
    var expanded by rememberSaveable(projectId) { mutableStateOf(false) }
    var editingLessonId by rememberSaveable(projectId) { mutableStateOf<String?>(null) }
    var editLessonDraft by rememberSaveable(projectId) { mutableStateOf("") }
    var confirmingDeleteId by rememberSaveable(projectId) { mutableStateOf<String?>(null) }
    var lastObservedSaveEpoch by rememberSaveable(projectId) { mutableStateOf(knowledge.lessonSaveEpoch) }
    var draftCopied by remember(projectId) { mutableStateOf(false) }

    LaunchedEffect(draftCopied) {
        if (draftCopied) {
            delay(1_600L)
            draftCopied = false
        }
    }

    // Close edit/delete only on confirmed success (NOT on 409 lesson_changed conflict!).
    LaunchedEffect(knowledge.lessonSaveEpoch) {
        if (knowledge.lessonSaveEpoch > lastObservedSaveEpoch) {
            lastObservedSaveEpoch = knowledge.lessonSaveEpoch
            editingLessonId = null
            editLessonDraft = ""
            confirmingDeleteId = null
        }
    }

    val projectEntryKey = "${KnowledgeKind.Projects.wire}/$projectId"
    val conflictDraft = knowledge.lessonConflictDraft?.takeIf { it.entryKey == projectEntryKey }
    val orphanedLocalDraft = if (
        editingLessonId != null &&
        editLessonDraft.isNotBlank() &&
        knowledge.lessons.none { it.id == editingLessonId }
    ) {
        editLessonDraft
    } else {
        null
    }
    val preservedDraftText = conflictDraft?.text ?: orphanedLocalDraft
    val anyLessonMutating = knowledge.mutatingLessonIds.isNotEmpty()

    val toggleLabel = if (knowledge.lessonsLoaded && knowledge.lessons.isNotEmpty()) {
        stringResource(R.string.spacepro_knowledge_lessons_toggle_count, knowledge.lessons.size)
    } else {
        stringResource(R.string.spacepro_knowledge_lessons_toggle)
    }
    val expandedState = stringResource(
        if (expanded) R.string.spacepro_state_expanded else R.string.spacepro_state_collapsed,
    )

    Column(
        modifier = Modifier
            .fillMaxWidth()
            .readingSurface(fill = palette.readingInset)
            .border(1.dp, palette.subtleBorder, RoundedCornerShape(SpatialTokens.CardRadius))
            .padding(16.dp),
        verticalArrangement = Arrangement.spacedBy(SpatialTokens.GapCozy),
    ) {
        Row(
            modifier = Modifier.fillMaxWidth(),
            verticalAlignment = Alignment.CenterVertically,
            horizontalArrangement = Arrangement.spacedBy(SpatialTokens.GapCozy),
        ) {
            Button(
                onClick = { expanded = !expanded },
                size = ButtonDefaults.Regular,
                modifier = Modifier
                    .spatialCompactHitTarget()
                    .semantics { stateDescription = expandedState },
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
                    onClick = onReload,
                    enabled = !knowledge.lessonsLoading && !anyLessonMutating,
                )
            }
        }

        if (!expanded) return

        if (knowledge.lessonsLoading && knowledge.lessons.isEmpty()) {
            Text(
                text = stringResource(R.string.spacepro_knowledge_lessons_loading),
                style = spatialMetaStyle(),
                color = palette.secondaryInk,
            )
            return
        }

        if (!knowledge.lessonsError.isNullOrBlank()) {
            Text(
                text = knowledge.lessonsError,
                style = spatialMetaStyle(),
                color = palette.dangerAccent,
            )
        }

        if (!preservedDraftText.isNullOrBlank()) {
            Column(
                modifier = Modifier
                    .fillMaxWidth()
                    .clip(RoundedCornerShape(SpatialTokens.ControlRadius))
                    .background(palette.dangerContainer)
                    .border(1.dp, palette.dangerAccent.copy(alpha = 0.45f), RoundedCornerShape(SpatialTokens.ControlRadius))
                    .padding(12.dp),
                verticalArrangement = Arrangement.spacedBy(8.dp),
            ) {
                Text(
                    text = stringResource(R.string.spacepro_knowledge_lesson_draft_title),
                    style = spatialMetaStyle().copy(fontWeight = FontWeight.SemiBold),
                    color = palette.dangerAccent,
                )
                Text(
                    text = preservedDraftText,
                    style = spatialBodyStyle(),
                    color = palette.primaryInk,
                )
                Row(horizontalArrangement = Arrangement.spacedBy(SpatialTokens.GapCozy)) {
                    SpatialGitPillButton(
                        label = stringResource(
                            if (draftCopied) R.string.spacepro_code_copied
                            else R.string.spacepro_knowledge_lesson_draft_copy,
                        ),
                        onClick = {
                            val clipboard = context.getSystemService(Context.CLIPBOARD_SERVICE) as? ClipboardManager
                            clipboard?.setPrimaryClip(
                                ClipData.newPlainText(
                                    "lesson_draft",
                                    ShareRedact.stripHubCredentialsInText(preservedDraftText),
                                ),
                            )
                            confirmHaptic()
                            playSound(SpatialSoundCue.Success)
                            draftCopied = true
                        },
                        tone = SpatialGitButtonTone.Primary,
                    )
                    SpatialGitPillButton(
                        label = stringResource(R.string.spacepro_knowledge_lesson_draft_discard),
                        onClick = {
                            if (editingLessonId != null && knowledge.lessons.none { it.id == editingLessonId }) {
                                editingLessonId = null
                                editLessonDraft = ""
                            }
                            onDismissConflictDraft()
                        },
                    )
                }
            }
        }

        if (knowledge.lessonsLoaded && !knowledge.lessonsEnabled && knowledge.lessons.isEmpty()) {
            Text(
                text = stringResource(R.string.spacepro_knowledge_lessons_disabled),
                style = spatialMetaStyle(),
                color = palette.secondaryInk,
            )
            return
        }

        if (knowledge.lessons.isEmpty()) {
            Text(
                text = stringResource(R.string.spacepro_knowledge_lessons_empty),
                style = spatialMetaStyle(),
                color = palette.secondaryInk,
            )
            return
        }

        knowledge.lessons.forEach { lesson ->
            val isEditing = editingLessonId == lesson.id
            val isConfirmingDelete = confirmingDeleteId == lesson.id
            Column(
                modifier = Modifier
                    .fillMaxWidth()
                    .clip(RoundedCornerShape(SpatialTokens.ControlRadius))
                    .background(palette.cardSurface)
                    .border(1.dp, palette.subtleBorder, RoundedCornerShape(SpatialTokens.ControlRadius))
                    .padding(12.dp),
                verticalArrangement = Arrangement.spacedBy(8.dp),
            ) {
                FlowRow(
                    horizontalArrangement = Arrangement.spacedBy(8.dp),
                    verticalArrangement = Arrangement.spacedBy(6.dp),
                ) {
                    WorkbenchTag(
                        label = localizedLessonKind(lesson.kind),
                        accent = when (lesson.kind) {
                            ProjectLessonKind.RepeatedMistake -> palette.dangerAccent
                            ProjectLessonKind.MissingContext -> palette.workingText
                            ProjectLessonKind.Improvement -> palette.positiveText
                            else -> palette.accent
                        },
                    )
                    if (lesson.seen > 1) {
                        WorkbenchTag(
                            label = stringResource(R.string.spacepro_knowledge_lesson_seen_count, lesson.seen),
                            accent = palette.secondaryInk,
                        )
                    }
                    if (lesson.edited) {
                        WorkbenchTag(
                            label = stringResource(R.string.spacepro_knowledge_lesson_edited_tag),
                            accent = palette.accent,
                        )
                    }
                    if (lesson.stale) {
                        WorkbenchTag(
                            label = stringResource(R.string.spacepro_knowledge_lesson_stale_tag),
                            accent = palette.tertiaryInk,
                        )
                    }
                }
                Text(
                    text = lesson.text,
                    style = spatialBodyStyle(),
                    color = palette.primaryInk,
                )
                if (lesson.sources.isNotEmpty()) {
                    FlowRow(
                        horizontalArrangement = Arrangement.spacedBy(8.dp),
                        verticalArrangement = Arrangement.spacedBy(6.dp),
                    ) {
                        lesson.sources.take(3).forEach { src ->
                            val label = src.title?.takeIf(String::isNotBlank) ?: src.todoId
                            if (label.isNotBlank()) {
                                WorkbenchTag(label = label, accent = palette.tertiaryInk)
                            }
                        }
                    }
                }

                if (isEditing) {
                    val runeCount = SpatialKnowledgeWriteModel.lessonRuneCount(editLessonDraft)
                    val tooLong = runeCount > SpatialKnowledgeWriteModel.MAX_LESSON_RUNES
                    SpatialKnowledgeTextInput(
                        value = editLessonDraft,
                        onValueChange = { editLessonDraft = it },
                        placeholder = stringResource(R.string.spacepro_knowledge_lesson_edit_placeholder),
                        enabled = !anyLessonMutating,
                        multiline = true,
                    )
                    if (tooLong) {
                        Text(
                            text = stringResource(
                                R.string.spacepro_knowledge_err_lesson_too_long,
                                SpatialKnowledgeWriteModel.MAX_LESSON_RUNES,
                            ),
                            style = spatialMetaStyle(),
                            color = palette.dangerAccent,
                        )
                    }
                    Row(horizontalArrangement = Arrangement.spacedBy(SpatialTokens.GapCozy)) {
                        SpatialGitPillButton(
                            label = stringResource(R.string.spacepro_cancel),
                            onClick = { editingLessonId = null },
                            enabled = !anyLessonMutating,
                        )
                        SpatialGitPillButton(
                            label = stringResource(R.string.spacepro_knowledge_lesson_save_cta),
                            onClick = { onEditLesson(lesson.id, editLessonDraft) },
                            enabled = !anyLessonMutating &&
                                runeCount in 1..SpatialKnowledgeWriteModel.MAX_LESSON_RUNES &&
                                editLessonDraft.trim() != lesson.text.trim(),
                            tone = SpatialGitButtonTone.Primary,
                        )
                    }
                } else if (isConfirmingDelete) {
                    Row(horizontalArrangement = Arrangement.spacedBy(SpatialTokens.DestructiveGap)) {
                        SpatialGitPillButton(
                            label = stringResource(R.string.spacepro_cancel),
                            onClick = { confirmingDeleteId = null },
                            enabled = !anyLessonMutating,
                        )
                        SpatialGitPillButton(
                            label = stringResource(R.string.spacepro_knowledge_lesson_delete_confirm),
                            onClick = { onDeleteLesson(lesson.id) },
                            enabled = !anyLessonMutating,
                            tone = SpatialGitButtonTone.DangerSolid,
                        )
                    }
                } else {
                    Row(horizontalArrangement = Arrangement.spacedBy(SpatialTokens.GapCozy)) {
                        SpatialGitPillButton(
                            label = stringResource(R.string.spacepro_knowledge_edit_cta),
                            onClick = {
                                editingLessonId = lesson.id
                                editLessonDraft = lesson.text
                                confirmingDeleteId = null
                            },
                            enabled = !anyLessonMutating,
                        )
                        SpatialGitPillButton(
                            label = stringResource(R.string.spacepro_knowledge_lesson_delete_cta),
                            onClick = {
                                confirmingDeleteId = lesson.id
                                editingLessonId = null
                            },
                            enabled = !anyLessonMutating,
                            tone = SpatialGitButtonTone.DangerSubtle,
                        )
                    }
                }
            }
        }
    }
}

@Composable
internal fun SpatialKnowledgeRemovedLinksCard(
    entryKey: String,
    entryKind: KnowledgeKind,
    removed: List<KnowledgeEntry>,
    mutatingLinkKeys: Set<String>,
    onRestoreLink: (KnowledgeKind, String) -> Unit,
) {
    val palette = LocalSpatialPalette.current
    var expanded by rememberSaveable(entryKey) { mutableStateOf(false) }
    val expandedState = stringResource(
        if (expanded) R.string.spacepro_state_expanded else R.string.spacepro_state_collapsed,
    )
    Column(
        modifier = Modifier
            .fillMaxWidth()
            .readingSurface(fill = palette.readingInset)
            .border(1.dp, palette.subtleBorder, RoundedCornerShape(SpatialTokens.CardRadius))
            .padding(16.dp),
        verticalArrangement = Arrangement.spacedBy(SpatialTokens.GapCozy),
    ) {
        Button(
            onClick = { expanded = !expanded },
            size = ButtonDefaults.Regular,
            modifier = Modifier
                .spatialCompactHitTarget()
                .semantics { stateDescription = expandedState },
            colors = ButtonDefaults.buttonColors(
                containerColor = if (expanded) palette.accentFill else palette.controlFill,
                contentColor = if (expanded) palette.onAccent else palette.primaryInk,
            ),
        ) {
            Text(
                text = stringResource(R.string.spacepro_knowledge_removed_links_title, removed.size),
                style = spatialMetaStyle(),
                maxLines = 1,
            )
        }
        if (!expanded) return
        removed.take(10).forEach { item ->
            val linkKind = KnowledgeKind.fromWire(item.kind)
            val busy = item.key in mutatingLinkKeys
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
                Column(modifier = Modifier.weight(1f), verticalArrangement = Arrangement.spacedBy(2.dp)) {
                    Text(
                        text = item.name.ifBlank { item.id },
                        style = spatialBodyStyle(),
                        color = palette.primaryInk,
                        maxLines = 1,
                        overflow = TextOverflow.Ellipsis,
                    )
                    Text(
                        text = item.key,
                        style = spatialMetaStyle().copy(fontFamily = FontFamily.Monospace),
                        color = palette.secondaryInk,
                        maxLines = 1,
                        overflow = TextOverflow.Ellipsis,
                    )
                }
                if (linkKind != null && SpatialKnowledgeWriteModel.canMutateLink(entryKind, linkKind)) {
                    SpatialGitPillButton(
                        label = stringResource(R.string.spacepro_knowledge_link_restore_cta),
                        onClick = { onRestoreLink(linkKind, item.id) },
                        enabled = !busy,
                    )
                }
            }
        }
    }
}

@OptIn(ExperimentalLayoutApi::class)
@Composable
private fun MilestoneStatePickerRow(
    selectedWire: String,
    enabled: Boolean,
    onSelectWire: (String) -> Unit,
) {
    val options = listOf(
        KnowledgeMilestoneState.Open,
        KnowledgeMilestoneState.Accepted,
        KnowledgeMilestoneState.NotAccepted,
    )
    FlowRow(
        horizontalArrangement = Arrangement.spacedBy(8.dp),
        verticalArrangement = Arrangement.spacedBy(8.dp),
    ) {
        options.forEach { option ->
            val selected = selectedWire == option.wire
            SpatialGitPillButton(
                label = localizedMilestoneState(option),
                onClick = { onSelectWire(option.wire) },
                enabled = enabled,
                tone = if (selected) SpatialGitButtonTone.Primary else SpatialGitButtonTone.Neutral,
                selected = selected,
            )
        }
    }
}

@Composable
internal fun SpatialKnowledgeTextInput(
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
internal fun localizedProjectStatus(status: String): String = when (status.lowercase()) {
    "active" -> stringResource(R.string.spacepro_knowledge_status_active)
    "paused" -> stringResource(R.string.spacepro_knowledge_status_paused)
    "done" -> stringResource(R.string.spacepro_knowledge_status_done)
    "ignored" -> stringResource(R.string.spacepro_knowledge_status_ignored)
    else -> status
}

@Composable
private fun localizedMilestoneState(state: KnowledgeMilestoneState): String = when (state) {
    KnowledgeMilestoneState.Accepted -> stringResource(R.string.spacepro_knowledge_milestone_state_accepted)
    KnowledgeMilestoneState.NotAccepted -> stringResource(R.string.spacepro_knowledge_milestone_state_not_accepted)
    else -> stringResource(R.string.spacepro_knowledge_milestone_state_open)
}

@Composable
private fun localizedLessonKind(kind: ProjectLessonKind): String = when (kind) {
    ProjectLessonKind.RepeatedMistake -> stringResource(R.string.spacepro_knowledge_lesson_kind_repeated)
    ProjectLessonKind.MissingContext -> stringResource(R.string.spacepro_knowledge_lesson_kind_missing)
    ProjectLessonKind.WastedStep -> stringResource(R.string.spacepro_knowledge_lesson_kind_wasted)
    ProjectLessonKind.Improvement -> stringResource(R.string.spacepro_knowledge_lesson_kind_improvement)
    ProjectLessonKind.Unknown -> stringResource(R.string.spacepro_knowledge_lesson_kind_other)
}
