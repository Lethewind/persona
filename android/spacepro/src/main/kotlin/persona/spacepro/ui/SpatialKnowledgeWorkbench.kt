package persona.spacepro.ui

import android.content.ClipData
import android.content.ClipboardManager
import android.content.Context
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
import androidx.compose.foundation.layout.defaultMinSize
import androidx.compose.foundation.layout.fillMaxWidth
import androidx.compose.foundation.layout.padding
import androidx.compose.foundation.lazy.LazyColumn
import androidx.compose.foundation.lazy.items
import androidx.compose.foundation.lazy.itemsIndexed
import androidx.compose.foundation.rememberScrollState
import androidx.compose.foundation.shape.RoundedCornerShape
import androidx.compose.foundation.text.BasicTextField
import androidx.compose.foundation.text.KeyboardOptions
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
import androidx.compose.ui.graphics.SolidColor
import androidx.compose.ui.platform.LocalContext
import androidx.compose.ui.res.stringResource
import androidx.compose.ui.semantics.Role
import androidx.compose.ui.semantics.contentDescription
import androidx.compose.ui.semantics.semantics
import androidx.compose.ui.text.font.FontWeight
import androidx.compose.ui.text.input.ImeAction
import androidx.compose.ui.text.style.TextOverflow
import androidx.compose.ui.unit.dp
import com.pico.spatial.ui.design.Button
import com.pico.spatial.ui.design.ButtonDefaults
import com.pico.spatial.ui.design.PicoTheme
import com.pico.spatial.ui.design.Text
import com.pico.spatial.ui.foundation.hover.spatialHoverEffect
import kotlinx.coroutines.delay
import persona.core.contracts.api.KnowledgeDetailResponse
import persona.core.contracts.api.KnowledgeEntry
import persona.core.contracts.api.KnowledgeKind
import persona.spacepro.R
import persona.spacepro.state.SpatialAssistantMemoryState
import persona.spacepro.state.SpatialKnowledgeFilesModel
import persona.spacepro.state.SpatialKnowledgeNoticeKind
import persona.spacepro.state.SpatialKnowledgeSection
import persona.spacepro.state.SpatialKnowledgeState
import persona.spacepro.state.SpatialKnowledgeWriteModel

@OptIn(ExperimentalLayoutApi::class)
@Composable
internal fun SpatialKnowledgeWorkbench(
    knowledge: SpatialKnowledgeState,
    assistantMemory: SpatialAssistantMemoryState = SpatialAssistantMemoryState(),
    badge: String?,
    canOpenWeb: Boolean,
    callbacks: KnowledgeWorkbenchCallbacks,
    onOpenWebView: () -> Unit,
    modifier: Modifier = Modifier,
) {
    val palette = LocalSpatialPalette.current
    val kinds = SpatialKnowledgeWriteModel.AllKinds
    val selectedDetail = knowledge.selectedDetail

    Column(
        modifier = modifier,
        verticalArrangement = Arrangement.spacedBy(SpatialTokens.GapMin),
    ) {
        KnowledgeSectionSwitcherRow(
            activeSection = assistantMemory.activeSection,
            onSelectSection = callbacks.assistantMemory.onSelectSection,
        )

        if (assistantMemory.activeSection != SpatialKnowledgeSection.KnowledgeBase) {
            SpatialAssistantMemoryPane(
                memoryState = assistantMemory,
                badge = badge,
                canOpenWeb = canOpenWeb,
                actions = callbacks.assistantMemory,
                onOpenWebView = onOpenWebView,
                modifier = Modifier.weight(1f).fillMaxWidth(),
            )
            return
        }
        WorkbenchActionToolbar(
            badge = badge,
            loading = knowledge.loading || knowledge.detailLoading || knowledge.savingEntry,
            canOpenWeb = canOpenWeb,
            onRefresh = callbacks.onRefresh,
            onOpenWebView = onOpenWebView,
        ) {
            Row(
                modifier = Modifier.horizontalScroll(rememberScrollState()),
                horizontalArrangement = Arrangement.spacedBy(SpatialTokens.GapCozy),
                verticalAlignment = Alignment.CenterVertically,
            ) {
                kinds.forEach { kind ->
                    val selected = knowledge.selectedKind == kind && knowledge.selectedEntryKey == null
                    SpatialGitPillButton(
                        label = knowledgeKindLabel(kind),
                        onClick = { callbacks.onSelectKind(kind) },
                        tone = if (selected) SpatialGitButtonTone.Primary else SpatialGitButtonTone.Neutral,
                        selected = selected,
                    )
                }
            }
        }

        if (knowledge.selectedEntryKey != null) {
            SpatialKnowledgeDetailPane(
                entryKey = knowledge.selectedEntryKey,
                knowledge = knowledge,
                detailResponse = selectedDetail,
                callbacks = callbacks,
                modifier = Modifier.weight(1f).fillMaxWidth(),
            )
            return
        }

        // Spatial search input (zero autoFocus) with atomic dismiss button.
        val searchPlaceholder = stringResource(R.string.spacepro_knowledge_search_placeholder)
        Row(
            modifier = Modifier
                .fillMaxWidth()
                .defaultMinSize(minHeight = SpatialTokens.CompactHitMin)
                .readingSurface(fill = palette.readingInset)
                .border(1.dp, palette.subtleBorder, RoundedCornerShape(SpatialTokens.CardRadius))
                .padding(horizontal = 16.dp, vertical = 10.dp),
            verticalAlignment = Alignment.CenterVertically,
            horizontalArrangement = Arrangement.spacedBy(SpatialTokens.GapCozy),
        ) {
            Box(modifier = Modifier.weight(1f)) {
                if (knowledge.searchQuery.isEmpty()) {
                    Text(
                        text = searchPlaceholder,
                        style = spatialBodyStyle(),
                        color = PicoTheme.colorScheme.labelTertiary,
                        maxLines = 1,
                        overflow = TextOverflow.Ellipsis,
                    )
                }
                BasicTextField(
                    value = knowledge.searchQuery,
                    onValueChange = callbacks.onSearchQueryChange,
                    singleLine = true,
                    textStyle = spatialBodyStyle().copy(color = PicoTheme.colorScheme.labelPrimary),
                    cursorBrush = SolidColor(palette.accent),
                    keyboardOptions = KeyboardOptions(imeAction = ImeAction.Search),
                    modifier = Modifier
                        .fillMaxWidth()
                        .semantics { contentDescription = searchPlaceholder },
                )
            }
            if (knowledge.searchQuery.isNotEmpty()) {
                val dismiss: () -> Unit = { callbacks.onSearchQueryChange("") }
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

        knowledge.feedback?.let { fb ->
            SpatialKnowledgeFeedbackBanner(
                feedback = fb,
                canUndo = false,
                undoBusy = false,
                onUndo = {},
                onDismiss = callbacks.onDismissFeedback,
            )
        }

        val err = knowledge.error
        if (!err.isNullOrBlank()) {
            Row(
                modifier = Modifier
                    .fillMaxWidth()
                    .readingSurface(fill = palette.dangerContainer)
                    .padding(horizontal = 18.dp, vertical = 12.dp),
                verticalAlignment = Alignment.CenterVertically,
                horizontalArrangement = Arrangement.spacedBy(12.dp),
            ) {
                Text(
                    text = err,
                    style = spatialMetaStyle(),
                    color = palette.dangerAccent,
                    modifier = Modifier.weight(1f),
                )
                val retry: () -> Unit = callbacks.onRefresh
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

        val searching = knowledge.searchQuery.trim().isNotEmpty()

        // Background topic curation preference on Topics tab (when supported by the hub).
        if (!searching &&
            knowledge.selectedKind == KnowledgeKind.Topics &&
            knowledge.topicsCurationSupported &&
            knowledge.topicsCurationEnabled != null
        ) {
            SpatialKnowledgeTopicsCurationCard(
                enabled = knowledge.topicsCurationEnabled,
                toggling = knowledge.togglingTopicsCuration,
                onToggle = callbacks.onSetTopicsCuration,
            )
        }

        // Server-returned tag filter strip for the active kind.
        if (!searching && knowledge.availableTags.isNotEmpty()) {
            Row(
                modifier = Modifier
                    .fillMaxWidth()
                    .horizontalScroll(rememberScrollState()),
                horizontalArrangement = Arrangement.spacedBy(8.dp),
                verticalAlignment = Alignment.CenterVertically,
            ) {
                val allSelected = knowledge.selectedTag == null
                SpatialGitPillButton(
                    label = stringResource(R.string.spacepro_knowledge_all_tags),
                    onClick = { callbacks.onSelectTag(null) },
                    tone = if (allSelected) SpatialGitButtonTone.Primary else SpatialGitButtonTone.Neutral,
                    selected = allSelected,
                )
                knowledge.availableTags.take(12).forEach { tag ->
                    val selected = knowledge.selectedTag.equals(tag, ignoreCase = true)
                    SpatialGitPillButton(
                        label = "#$tag",
                        onClick = { callbacks.onSelectTag(tag) },
                        tone = if (selected) SpatialGitButtonTone.Primary else SpatialGitButtonTone.Neutral,
                        selected = selected,
                    )
                }
            }
        }

        if (searching) {
            val searchErr = knowledge.searchError
            if (knowledge.searching) {
                WorkbenchEmptyCard(message = stringResource(R.string.spacepro_knowledge_searching))
            } else if (!searchErr.isNullOrBlank()) {
                Row(
                    modifier = Modifier
                        .fillMaxWidth()
                        .readingSurface(fill = palette.dangerContainer)
                        .padding(horizontal = 18.dp, vertical = 12.dp),
                    verticalAlignment = Alignment.CenterVertically,
                    horizontalArrangement = Arrangement.spacedBy(12.dp),
                ) {
                    Text(
                        text = searchErr,
                        style = spatialMetaStyle(),
                        color = palette.dangerAccent,
                        modifier = Modifier.weight(1f),
                    )
                    val retry: () -> Unit = { callbacks.onSearchQueryChange(knowledge.searchQuery) }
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
            } else if (knowledge.searchHits.isEmpty()) {
                WorkbenchEmptyCard(message = stringResource(R.string.spacepro_knowledge_search_empty))
            } else {
                LazyColumn(
                    modifier = Modifier.weight(1f).fillMaxWidth(),
                    verticalArrangement = Arrangement.spacedBy(SpatialTokens.GapCozy),
                    contentPadding = PaddingValues(bottom = 140.dp),
                ) {
                    itemsIndexed(knowledge.searchHits, key = { idx, hit -> "hit:$idx:${hit.path}" }) { _, hit ->
                        val target = remember(hit.path) { SpatialKnowledgeFilesModel.parseHitTarget(hit.path) }
                        val expand: () -> Unit = {
                            if (target != null) {
                                callbacks.onOpenEntry(target.first, target.second, knowledge.searchQuery.trim())
                            }
                        }
                        Column(
                            modifier = Modifier
                                .fillMaxWidth()
                                .defaultMinSize(minHeight = SpatialTokens.HitMin)
                                .readingSurface(fill = palette.readingInset)
                                .border(1.dp, palette.subtleBorder, RoundedCornerShape(SpatialTokens.CardRadius))
                                .spatialControlFocus(SpatialTokens.CardRadius)
                                .spatialHoverEffect()
                                .then(
                                    if (target != null) Modifier.clickable(role = Role.Button, onClick = expand)
                                    else Modifier,
                                )
                                .padding(horizontal = 20.dp, vertical = 16.dp),
                            verticalArrangement = Arrangement.spacedBy(6.dp),
                        ) {
                            Text(
                                text = hit.path,
                                style = spatialMetaStyle().copy(fontWeight = FontWeight.SemiBold),
                                color = palette.accent,
                                maxLines = 1,
                                overflow = TextOverflow.Ellipsis,
                            )
                            Text(
                                text = hit.line,
                                style = spatialBodyStyle(),
                                color = PicoTheme.colorScheme.labelPrimary,
                                maxLines = 3,
                                overflow = TextOverflow.Ellipsis,
                            )
                        }
                    }
                }
            }
        } else if (knowledge.loading && knowledge.entries.isEmpty()) {
            WorkbenchEmptyCard(message = stringResource(R.string.spacepro_knowledge_loading))
        } else if (knowledge.entries.isEmpty()) {
            WorkbenchEmptyCard(message = stringResource(R.string.spacepro_knowledge_empty))
        } else {
            LazyColumn(
                modifier = Modifier.weight(1f).fillMaxWidth(),
                verticalArrangement = Arrangement.spacedBy(SpatialTokens.GapCozy),
                contentPadding = PaddingValues(bottom = 140.dp),
            ) {
                items(knowledge.entries, key = { it.key }) { entry ->
                    KnowledgeEntryCard(
                        entry = entry,
                        onOpen = {
                            val resolvedKind = KnowledgeKind.fromWire(entry.kind) ?: knowledge.selectedKind
                            callbacks.onOpenEntry(resolvedKind, entry.id, null)
                        },
                    )
                }
            }
        }
    }
}

@OptIn(ExperimentalLayoutApi::class)
@Composable
private fun KnowledgeEntryCard(
    entry: KnowledgeEntry,
    onOpen: () -> Unit,
    canExclude: Boolean = false,
    excludeBusy: Boolean = false,
    onExclude: ((lockLists: Boolean) -> Unit)? = null,
) {
    val palette = LocalSpatialPalette.current
    var excludeConfirmOpen by rememberSaveable(entry.key) { mutableStateOf(false) }
    var lockLists by rememberSaveable(entry.key) { mutableStateOf(false) }
    val expand: () -> Unit = onOpen

    Column(
        modifier = Modifier
            .fillMaxWidth()
            .defaultMinSize(minHeight = SpatialTokens.HitMin)
            .readingSurface(fill = palette.readingInset)
            .border(1.dp, palette.subtleBorder, RoundedCornerShape(SpatialTokens.CardRadius))
            .spatialControlFocus(SpatialTokens.CardRadius)
            .spatialHoverEffect()
            .clickable(role = Role.Button, onClick = expand)
            .padding(horizontal = 20.dp, vertical = 16.dp),
        verticalArrangement = Arrangement.spacedBy(8.dp),
    ) {
        Row(
            modifier = Modifier.fillMaxWidth(),
            verticalAlignment = Alignment.CenterVertically,
            horizontalArrangement = Arrangement.spacedBy(10.dp),
        ) {
            Text(
                text = entry.name.ifBlank { entry.id },
                style = spatialSubtitleStyle(),
                color = PicoTheme.colorScheme.labelPrimary,
                maxLines = 1,
                overflow = TextOverflow.Ellipsis,
                modifier = Modifier.weight(1f),
            )
            entry.importance?.takeIf(String::isNotBlank)?.let { imp ->
                val accent = when (imp.uppercase()) {
                    "P0" -> palette.dangerAccent
                    "P1" -> palette.workingText
                    else -> palette.secondaryInk
                }
                WorkbenchTag(label = imp.uppercase(), accent = accent)
            }
            if (!entry.updated.isNullOrBlank()) {
                Text(
                    text = entry.updated.orEmpty().take(10),
                    style = spatialMetaStyle(),
                    color = PicoTheme.colorScheme.labelTertiary,
                    maxLines = 1,
                )
            }
            if (canExclude && onExclude != null && !excludeConfirmOpen) {
                SpatialGitPillButton(
                    label = stringResource(R.string.spacepro_knowledge_link_exclude_cta),
                    onClick = { excludeConfirmOpen = true },
                    enabled = !excludeBusy,
                    tone = SpatialGitButtonTone.DangerSubtle,
                )
            }
        }
        if (!entry.oneLine.isNullOrBlank()) {
            Text(
                text = entry.oneLine.orEmpty(),
                style = spatialBodyStyle(),
                color = PicoTheme.colorScheme.labelSecondary,
                maxLines = 2,
                overflow = TextOverflow.Ellipsis,
            )
        }
        val tags = entry.tags.orEmpty().filter(String::isNotBlank)
        if (tags.isNotEmpty() || !entry.source.isNullOrBlank()) {
            FlowRow(
                horizontalArrangement = Arrangement.spacedBy(8.dp),
                verticalArrangement = Arrangement.spacedBy(6.dp),
            ) {
                entry.source?.takeIf(String::isNotBlank)?.let { src ->
                    WorkbenchTag(label = src, accent = palette.unreadText)
                }
                tags.take(4).forEach { tag ->
                    WorkbenchTag(label = "#$tag", accent = palette.accent)
                }
            }
        }
        if (canExclude && onExclude != null && excludeConfirmOpen) {
            Column(
                modifier = Modifier
                    .fillMaxWidth()
                    .clip(RoundedCornerShape(SpatialTokens.ControlRadius))
                    .background(palette.dangerContainer)
                    .border(1.dp, palette.dangerAccent.copy(alpha = 0.45f), RoundedCornerShape(SpatialTokens.ControlRadius))
                    .padding(12.dp),
                verticalArrangement = Arrangement.spacedBy(SpatialTokens.GapCozy),
            ) {
                SpatialWorktreeSwitchPill(
                    label = stringResource(R.string.spacepro_knowledge_link_lock_lists),
                    checked = lockLists,
                    onCheckedChange = { lockLists = it },
                    enabled = !excludeBusy,
                )
                Row(horizontalArrangement = Arrangement.spacedBy(SpatialTokens.DestructiveGap)) {
                    SpatialGitPillButton(
                        label = stringResource(R.string.spacepro_cancel),
                        onClick = { excludeConfirmOpen = false },
                        enabled = !excludeBusy,
                    )
                    SpatialGitPillButton(
                        label = stringResource(R.string.spacepro_knowledge_link_exclude_confirm),
                        onClick = {
                            onExclude(lockLists)
                            excludeConfirmOpen = false
                        },
                        enabled = !excludeBusy,
                        tone = SpatialGitButtonTone.DangerSolid,
                    )
                }
            }
        }
    }
}

@OptIn(ExperimentalLayoutApi::class)
@Composable
private fun SpatialKnowledgeDetailPane(
    entryKey: String,
    knowledge: SpatialKnowledgeState,
    detailResponse: KnowledgeDetailResponse?,
    callbacks: KnowledgeWorkbenchCallbacks,
    modifier: Modifier = Modifier,
) {
    val palette = LocalSpatialPalette.current
    val context = LocalContext.current
    val confirmHaptic = rememberSpatialConfirmHaptic()
    val playSound = rememberSpatialAudioFeedback()
    var copied by remember(entryKey) { mutableStateOf(false) }
    var editorOpen by rememberSaveable(entryKey) { mutableStateOf(false) }

    LaunchedEffect(copied) {
        if (copied) {
            delay(1_600L)
            copied = false
        }
    }

    val resolvedKind = detailResponse?.detail?.kind?.let(KnowledgeKind::fromWire)
        ?: entryKey.substringBefore('/').let(KnowledgeKind::fromWire)
        ?: knowledge.selectedKind
    val resolvedId = detailResponse?.detail?.id?.ifBlank { null }
        ?: entryKey.substringAfter('/', "")
    val hasUndo = resolvedKind == KnowledgeKind.Projects &&
        knowledge.pendingTreeUndo?.entryKey == entryKey

    Column(
        modifier = modifier,
        verticalArrangement = Arrangement.spacedBy(SpatialTokens.GapCozy),
    ) {
        Row(
            modifier = Modifier.fillMaxWidth(),
            verticalAlignment = Alignment.CenterVertically,
            horizontalArrangement = Arrangement.spacedBy(SpatialTokens.GapCozy),
        ) {
            val back: () -> Unit = callbacks.onCloseEntry
            Button(
                onClick = back,
                size = ButtonDefaults.Regular,
                modifier = Modifier.spatialCompactHitTarget(),
                colors = ButtonDefaults.buttonColors(
                    containerColor = palette.controlFill,
                    contentColor = palette.primaryInk,
                ),
            ) {
                Text(stringResource(R.string.spacepro_web_back), style = spatialMetaStyle(), maxLines = 1)
            }
            if (detailResponse != null) {
                SpatialGitPillButton(
                    label = stringResource(R.string.spacepro_knowledge_edit_cta),
                    onClick = { editorOpen = !editorOpen },
                    enabled = !knowledge.savingEntry,
                    tone = if (editorOpen) SpatialGitButtonTone.Primary else SpatialGitButtonTone.Neutral,
                    selected = editorOpen,
                )
                val copyText: () -> Unit = {
                    val plain = SpatialKnowledgeFilesModel.formatKnowledgeCopyText(detailResponse)
                    val clipboard = context.getSystemService(Context.CLIPBOARD_SERVICE) as? ClipboardManager
                    clipboard?.setPrimaryClip(ClipData.newPlainText("knowledge", plain))
                    confirmHaptic()
                    playSound(SpatialSoundCue.Success)
                    copied = true
                }
                Button(
                    onClick = copyText,
                    size = ButtonDefaults.Regular,
                    modifier = Modifier.spatialCompactHitTarget(),
                    colors = ButtonDefaults.buttonColors(
                        containerColor = palette.controlFill,
                        contentColor = palette.primaryInk,
                    ),
                ) {
                    Text(
                        text = stringResource(if (copied) R.string.spacepro_code_copied else R.string.spacepro_code_copy),
                        style = spatialMetaStyle(),
                        maxLines = 1,
                    )
                }
            }
            Text(
                text = detailResponse?.detail?.path?.ifBlank { entryKey } ?: entryKey,
                style = spatialMetaStyle(),
                color = PicoTheme.colorScheme.labelSecondary,
                maxLines = 1,
                overflow = TextOverflow.Ellipsis,
                modifier = Modifier.weight(1f),
            )
        }

        knowledge.feedback?.let { fb ->
            val bannerAllowsUndo = hasUndo && (
                fb.noticeKind == SpatialKnowledgeNoticeKind.MilestoneSaved ||
                    fb.noticeKind == SpatialKnowledgeNoticeKind.MilestoneRemoved
                )
            SpatialKnowledgeFeedbackBanner(
                feedback = fb,
                canUndo = bannerAllowsUndo,
                undoBusy = knowledge.savingEntry,
                onUndo = { callbacks.onUndoTreeEdit(resolvedId) },
                onDismiss = callbacks.onDismissFeedback,
            )
        }

        if (knowledge.detailLoading && detailResponse == null) {
            WorkbenchEmptyCard(message = stringResource(R.string.spacepro_knowledge_loading))
            return
        }
        if (detailResponse == null) {
            WorkbenchEmptyCard(message = knowledge.error ?: stringResource(R.string.spacepro_knowledge_empty))
            return
        }

        val detail = detailResponse.detail
        val entryFallback = remember(entryKey, knowledge.entries) {
            knowledge.entries.firstOrNull { it.key == entryKey }
        }
        val meta = remember(detail.meta, entryFallback) {
            SpatialKnowledgeWriteModel.extractMeta(detail, entryFallback)
        }

        LazyColumn(
            modifier = Modifier.weight(1f).fillMaxWidth(),
            verticalArrangement = Arrangement.spacedBy(SpatialTokens.GapCozy),
            contentPadding = PaddingValues(bottom = 140.dp),
        ) {
            // Metadata summary strip & confirmed facts callout
            if (meta.importance.isNotEmpty() || meta.status.isNotEmpty() || meta.tags.isNotEmpty() || meta.pinned.isNotBlank()) {
                item(key = "kb_meta_summary") {
                    Column(
                        modifier = Modifier
                            .fillMaxWidth()
                            .readingSurface(fill = palette.readingInset)
                            .border(1.dp, palette.subtleBorder, RoundedCornerShape(SpatialTokens.CardRadius))
                            .padding(16.dp),
                        verticalArrangement = Arrangement.spacedBy(8.dp),
                    ) {
                        FlowRow(
                            horizontalArrangement = Arrangement.spacedBy(8.dp),
                            verticalArrangement = Arrangement.spacedBy(6.dp),
                        ) {
                            if (meta.importance.isNotEmpty()) {
                                WorkbenchTag(
                                    label = meta.importance,
                                    accent = if (meta.importance == "P0") palette.dangerAccent else palette.workingText,
                                )
                            }
                            if (meta.status.isNotEmpty()) {
                                WorkbenchTag(label = localizedProjectStatus(meta.status), accent = palette.positiveText)
                            }
                            if (meta.projectKind.isNotEmpty()) {
                                WorkbenchTag(
                                    label = stringResource(
                                        if (meta.projectKind == "short") R.string.spacepro_knowledge_project_kind_short
                                        else R.string.spacepro_knowledge_project_kind_long,
                                    ),
                                    accent = palette.secondaryInk,
                                )
                            }
                            meta.tags.forEach { tag ->
                                WorkbenchTag(label = "#$tag", accent = palette.accent)
                            }
                            meta.aliases.forEach { alias ->
                                WorkbenchTag(label = alias, accent = palette.tertiaryInk)
                            }
                        }
                        if (meta.pinned.isNotBlank()) {
                            Column(verticalArrangement = Arrangement.spacedBy(4.dp)) {
                                Text(
                                    text = stringResource(R.string.spacepro_knowledge_pinned_label),
                                    style = spatialMetaStyle().copy(fontWeight = FontWeight.SemiBold),
                                    color = palette.accent,
                                )
                                Text(
                                    text = meta.pinned,
                                    style = spatialBodyStyle(),
                                    color = palette.primaryInk,
                                )
                            }
                        }
                    }
                }
            }

            if (editorOpen) {
                item(key = "kb_metadata_editor") {
                    SpatialKnowledgeMetadataEditorCard(
                        entryKey = entryKey,
                        kind = resolvedKind,
                        baseline = meta,
                        saving = knowledge.savingEntry,
                        saveEpoch = knowledge.entrySaveEpoch,
                        onSave = { draft -> callbacks.onSaveEntryMetadata(resolvedKind, resolvedId, draft) },
                        onClose = { editorOpen = false },
                    )
                }
            }

            detailResponse.matches?.takeIf { it.isNotEmpty() }?.let { matches ->
                item(key = "kb_matches") {
                    SpatialKnowledgeMatchesCard(matches = matches)
                }
            }

            if (resolvedKind == KnowledgeKind.Projects) {
                item(key = "kb_project_tree") {
                    SpatialKnowledgeProjectTreeCard(
                        projectId = resolvedId,
                        tree = detailResponse.tree,
                        saving = knowledge.savingEntry,
                        milestoneSaveEpoch = knowledge.milestoneSaveEpoch,
                        hasUndo = hasUndo,
                        onOpenProject = { nextId -> callbacks.onOpenEntry(KnowledgeKind.Projects, nextId, null) },
                        onMutateMilestone = { edit -> callbacks.onMutateMilestone(resolvedId, edit) },
                        onUndo = { callbacks.onUndoTreeEdit(resolvedId) },
                    )
                }
                if (knowledge.lessonsSupported) {
                    item(key = "kb_project_lessons") {
                        SpatialKnowledgeProjectLessonsCard(
                            projectId = resolvedId,
                            knowledge = knowledge,
                            onReload = { callbacks.onReloadLessons(resolvedId) },
                            onEditLesson = { lessonId, text -> callbacks.onEditLesson(resolvedId, lessonId, text) },
                            onDeleteLesson = { lessonId -> callbacks.onDeleteLesson(resolvedId, lessonId) },
                            onDismissConflictDraft = callbacks.onDismissLessonConflictDraft,
                        )
                    }
                }
            }

            detailResponse.agents?.takeIf { it.isNotEmpty() }?.let { liveAgents ->
                item(key = "kb_project_agents") {
                    SpatialKnowledgeProjectAgentsCard(
                        agents = liveAgents,
                        onOpenAgentSession = callbacks.onOpenAgentSession,
                    )
                }
            }

            detailResponse.inbox?.takeIf { it.isNotEmpty() }?.let { chatInbox ->
                item(key = "kb_chat_inbox") {
                    SpatialKnowledgeChatInboxCard(items = chatInbox)
                }
            }

            detail.summary?.trim()?.takeIf(String::isNotEmpty)?.let { summaryMd ->
                item(key = "kb_summary") {
                    Box(
                        modifier = Modifier
                            .fillMaxWidth()
                            .readingSurface(fill = palette.readingInset)
                            .border(1.dp, palette.subtleBorder, RoundedCornerShape(SpatialTokens.CardRadius))
                            .padding(20.dp),
                    ) {
                        SpatialMarkdownText(markdown = summaryMd)
                    }
                }
            }

            detail.minutes?.takeIf { !it.isEmpty }?.let { minutes ->
                item(key = "kb_minutes") {
                    Column(
                        modifier = Modifier
                            .fillMaxWidth()
                            .readingSurface(fill = palette.readingInset)
                            .border(1.dp, palette.subtleBorder, RoundedCornerShape(SpatialTokens.CardRadius))
                            .padding(20.dp),
                        verticalArrangement = Arrangement.spacedBy(10.dp),
                    ) {
                        Text(
                            text = minutes.title?.ifBlank { null }
                                ?: stringResource(R.string.spacepro_knowledge_minutes_title),
                            style = spatialSubtitleStyle(),
                            color = PicoTheme.colorScheme.labelPrimary,
                        )
                        if (minutes.attendees.isNotEmpty()) {
                            Text(
                                text = minutes.attendees.joinToString(", "),
                                style = spatialMetaStyle(),
                                color = PicoTheme.colorScheme.labelSecondary,
                            )
                        }
                        if (minutes.points.isNotEmpty()) {
                            Text(
                                text = stringResource(R.string.spacepro_knowledge_minutes_points),
                                style = spatialMetaStyle().copy(fontWeight = FontWeight.SemiBold),
                                color = palette.accent,
                            )
                            minutes.points.forEach { item ->
                                val prefix = item.who?.takeIf(String::isNotBlank)?.let { "$it: " }.orEmpty()
                                Text(
                                    text = "• $prefix${item.text}",
                                    style = spatialBodyStyle(),
                                    color = PicoTheme.colorScheme.labelPrimary,
                                )
                            }
                        }
                        if (minutes.decisions.isNotEmpty()) {
                            Text(
                                text = stringResource(R.string.spacepro_knowledge_minutes_decisions),
                                style = spatialMetaStyle().copy(fontWeight = FontWeight.SemiBold),
                                color = palette.unreadText,
                            )
                            minutes.decisions.forEach { item ->
                                Text(
                                    text = "✓ ${item.text}",
                                    style = spatialBodyStyle(),
                                    color = PicoTheme.colorScheme.labelPrimary,
                                )
                            }
                        }
                        if (minutes.actions.isNotEmpty()) {
                            Text(
                                text = stringResource(R.string.spacepro_knowledge_minutes_actions),
                                style = spatialMetaStyle().copy(fontWeight = FontWeight.SemiBold),
                                color = palette.workingText,
                            )
                            minutes.actions.forEach { act ->
                                val metaText = listOfNotNull(act.who, act.by).filter(String::isNotBlank).joinToString(" · ")
                                Text(
                                    text = if (metaText.isNotEmpty()) "• ${act.what} ($metaText)" else "• ${act.what}",
                                    style = spatialBodyStyle(),
                                    color = PicoTheme.colorScheme.labelPrimary,
                                )
                            }
                        }
                    }
                }
            }

            detail.points?.takeIf { it.isNotEmpty() }?.let { topicPoints ->
                item(key = "kb_topic_points") {
                    Column(
                        modifier = Modifier
                            .fillMaxWidth()
                            .readingSurface(fill = palette.readingInset)
                            .border(1.dp, palette.subtleBorder, RoundedCornerShape(SpatialTokens.CardRadius))
                            .padding(20.dp),
                        verticalArrangement = Arrangement.spacedBy(10.dp),
                    ) {
                        Text(
                            text = stringResource(R.string.spacepro_knowledge_topic_points),
                            style = spatialSubtitleStyle(),
                            color = PicoTheme.colorScheme.labelPrimary,
                        )
                        topicPoints.forEach { pt ->
                            Column(verticalArrangement = Arrangement.spacedBy(4.dp)) {
                                FlowRow(horizontalArrangement = Arrangement.spacedBy(8.dp)) {
                                    if (pt.kind.isNotBlank()) {
                                        WorkbenchTag(label = pt.kind, accent = palette.accent)
                                    }
                                    pt.confirmed?.takeIf(String::isNotBlank)?.let { day ->
                                        WorkbenchTag(label = day, accent = PicoTheme.colorScheme.labelTertiary)
                                    }
                                }
                                Text(
                                    text = pt.text,
                                    style = spatialBodyStyle(),
                                    color = PicoTheme.colorScheme.labelPrimary,
                                )
                            }
                        }
                    }
                }
            }

            detail.links?.takeIf { it.isNotEmpty() }?.let { linked ->
                item(key = "kb_links_header") {
                    Text(
                        text = stringResource(R.string.spacepro_knowledge_related),
                        style = spatialMetaStyle().copy(fontWeight = FontWeight.SemiBold),
                        color = PicoTheme.colorScheme.labelSecondary,
                    )
                }
                items(linked.take(8), key = { "link:${it.key}" }) { linkEntry ->
                    val linkKind = KnowledgeKind.fromWire(linkEntry.kind)
                    val excludeHandler: ((Boolean) -> Unit)? =
                        if (linkKind != null && SpatialKnowledgeWriteModel.canMutateLink(resolvedKind, linkKind)) {
                            { lockLists ->
                                callbacks.onRemoveLink(resolvedKind, resolvedId, linkKind, linkEntry.id, lockLists)
                            }
                        } else {
                            null
                        }
                    KnowledgeEntryCard(
                        entry = linkEntry,
                        onOpen = {
                            if (linkKind != null) callbacks.onOpenEntry(linkKind, linkEntry.id, null)
                        },
                        canExclude = excludeHandler != null,
                        excludeBusy = linkEntry.key in knowledge.mutatingLinkKeys,
                        onExclude = excludeHandler,
                    )
                }
            }

            detail.removed?.takeIf { it.isNotEmpty() }?.let { removedLinks ->
                item(key = "kb_removed_links") {
                    SpatialKnowledgeRemovedLinksCard(
                        entryKey = entryKey,
                        entryKind = resolvedKind,
                        removed = removedLinks,
                        mutatingLinkKeys = knowledge.mutatingLinkKeys,
                        onRestoreLink = { linkKind, linkId ->
                            callbacks.onRestoreLink(resolvedKind, resolvedId, linkKind, linkId)
                        },
                    )
                }
            }
        }
    }
}

@Composable
private fun knowledgeKindLabel(kind: KnowledgeKind): String = stringResource(
    when (kind) {
        KnowledgeKind.Projects -> R.string.spacepro_knowledge_kind_projects
        KnowledgeKind.Chats -> R.string.spacepro_knowledge_kind_chats
        KnowledgeKind.People -> R.string.spacepro_knowledge_kind_people
        KnowledgeKind.Docs -> R.string.spacepro_knowledge_kind_docs
        KnowledgeKind.Meetings -> R.string.spacepro_knowledge_kind_meetings
        KnowledgeKind.Events -> R.string.spacepro_knowledge_kind_events
        KnowledgeKind.Recordings -> R.string.spacepro_knowledge_kind_recordings
        KnowledgeKind.Topics -> R.string.spacepro_knowledge_kind_topics
    },
)
