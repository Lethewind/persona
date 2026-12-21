package persona.spacepro.ui

import java.time.Instant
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
import androidx.compose.foundation.layout.fillMaxSize
import androidx.compose.foundation.layout.fillMaxWidth
import androidx.compose.foundation.layout.padding
import androidx.compose.foundation.lazy.LazyColumn
import androidx.compose.foundation.lazy.items
import androidx.compose.foundation.lazy.rememberLazyListState
import androidx.compose.foundation.rememberScrollState
import androidx.compose.foundation.shape.RoundedCornerShape
import androidx.compose.foundation.text.BasicTextField
import androidx.compose.foundation.text.KeyboardOptions
import androidx.compose.runtime.Composable
import androidx.compose.runtime.Immutable
import androidx.compose.runtime.LaunchedEffect
import androidx.compose.runtime.getValue
import androidx.compose.runtime.mutableIntStateOf
import androidx.compose.runtime.mutableStateOf
import androidx.compose.runtime.remember
import androidx.compose.runtime.rememberCoroutineScope
import androidx.compose.runtime.rememberUpdatedState
import androidx.compose.runtime.saveable.rememberSaveable
import androidx.compose.runtime.setValue
import androidx.compose.ui.Alignment
import androidx.compose.ui.Modifier
import androidx.compose.ui.draw.clip
import androidx.compose.ui.graphics.SolidColor
import androidx.compose.ui.platform.LocalContext
import androidx.compose.ui.platform.LocalResources
import androidx.compose.ui.res.pluralStringResource
import androidx.compose.ui.res.stringResource
import androidx.compose.ui.semantics.Role
import androidx.compose.ui.semantics.contentDescription
import androidx.compose.ui.semantics.semantics
import androidx.compose.ui.text.font.FontFamily
import androidx.compose.ui.text.font.FontWeight
import androidx.compose.ui.text.input.ImeAction
import androidx.compose.ui.text.style.TextOverflow
import androidx.compose.ui.unit.dp
import com.pico.spatial.ui.design.Button
import com.pico.spatial.ui.design.ButtonDefaults
import com.pico.spatial.ui.design.PicoTheme
import com.pico.spatial.ui.design.Text
import com.pico.spatial.ui.foundation.hover.spatialHoverEffect
import kotlinx.coroutines.Dispatchers
import kotlinx.coroutines.delay
import kotlinx.coroutines.launch
import kotlinx.coroutines.withContext
import persona.core.contracts.Item
import persona.core.contracts.Session
import persona.core.contracts.SessionKey
import persona.core.contracts.api.SessionFileEntry
import persona.core.contracts.api.SessionGitFile
import persona.core.contracts.api.SessionGitMergeMethod
import persona.spacepro.R
import persona.spacepro.state.SessionItemsLoadState
import persona.spacepro.state.SpatialGitStageState
import persona.spacepro.state.SpatialGitWriteModel
import persona.spacepro.state.SpatialGitWriteNoticeKind
import persona.spacepro.state.SpatialKnowledgeFilesModel
import persona.spacepro.state.SpatialQuotedReply
import persona.spacepro.state.SpatialSessionFilesState
import persona.spacepro.state.SpatialSessionFilesTab
import persona.spacepro.state.SpatialTranscriptActionsModel
import persona.spacepro.state.SpatialTranscriptMutationState
import persona.spacepro.state.TranscriptRow
import persona.spacepro.state.projectTranscriptRows
import java.util.Locale

@Immutable
data class SessionFilesActions(
    val onRefreshChanges: (SessionKey) -> Unit,
    val onToggleDiff: (SessionKey, String, Boolean) -> Unit,
    val onSelectTab: (SessionKey, SpatialSessionFilesTab) -> Unit,
    val onBrowseDirectory: (SessionKey, String?, Boolean) -> Unit,
    val onNavigateUp: (SessionKey) -> Unit,
    val onUpdateFileSearch: (SessionKey, String) -> Unit,
    val onOpenFilePreview: (SessionKey, String) -> Unit,
    val onCloseFilePreview: (SessionKey) -> Unit,
    val gitWrite: SessionGitWriteActions? = null,
    val onInsertQuoteToDraft: ((SessionKey, SpatialQuotedReply) -> Boolean)? = null,
    val onLoadOlderTranscript: ((SessionKey) -> Unit)? = null,
    val onLoadExportVisualizationMeta: (suspend (SessionKey, List<Item>) -> Map<String, persona.spacepro.state.SpatialExportVisualizationMeta>)? = null,
    val transcriptMutations: TranscriptMutationActions? = null,
)

/**
 * Cloud Crystal Session Files inspector inside the Agent inspector subwindow:
 * pairs Git Changes & Unified Diff inspection (Wave 7/30), a native repository File Browser
 * (Wave 29), and a Transcript Inspector with search, match jump, quote-to-composer, redacted
 * Markdown export, queue/undelivered recovery, branch, 2-step rewind, and in-place edit (Waves 38–39).
 */
@OptIn(ExperimentalLayoutApi::class)
@Composable
internal fun SpatialSessionFilesPane(
    sessionKey: SessionKey,
    filesState: SpatialSessionFilesState?,
    actions: SessionFilesActions?,
    hubGeneration: Long = 0L,
    session: Session? = null,
    transcriptTitle: String = "",
    transcriptSpeaker: String = "",
    transcriptComputerName: String? = null,
    transcriptCanSend: Boolean = false,
    transcriptItems: List<Item> = emptyList(),
    transcriptItemsLoad: SessionItemsLoadState? = null,
    transcriptLocalSending: Boolean = false,
    transcriptLocalQueued: Boolean = false,
    transcriptMutationState: SpatialTranscriptMutationState? = null,
    modifier: Modifier = Modifier,
) {
    val palette = LocalSpatialPalette.current
    val activeTab = filesState?.activeTab ?: SpatialSessionFilesTab.Changes
    val branchKey = filesState?.status?.branch.orEmpty()
    val prNumberKey = filesState?.gitPullRequest?.number ?: 0

    // Hoisted above Changes/Browse tab switches & LazyColumn recycling so typed Git drafts persist.
    var branchesOpen by rememberSaveable(sessionKey.machineId, sessionKey.sessionId) { mutableStateOf(false) }
    var prOpen by rememberSaveable(sessionKey.machineId, sessionKey.sessionId) { mutableStateOf(false) }
    var commitMessage by rememberSaveable(sessionKey.machineId, sessionKey.sessionId) { mutableStateOf("") }
    var newBranchName by rememberSaveable(sessionKey.machineId, sessionKey.sessionId) { mutableStateOf("") }
    var createPrTitle by rememberSaveable(sessionKey.machineId, sessionKey.sessionId, branchKey) { mutableStateOf("") }
    var createPrDraft by rememberSaveable(sessionKey.machineId, sessionKey.sessionId, branchKey) { mutableStateOf(false) }
    var mergeMethodName by rememberSaveable(sessionKey.machineId, sessionKey.sessionId, prNumberKey) {
        mutableStateOf(SessionGitMergeMethod.SQUASH.name)
    }
    val mergeMethod = remember(mergeMethodName) {
        runCatching { SessionGitMergeMethod.valueOf(mergeMethodName) }.getOrDefault(SessionGitMergeMethod.SQUASH)
    }

    var submittedCommitDraft by remember(sessionKey) { mutableStateOf<String?>(null) }
    var submittedBranchDraft by remember(sessionKey) { mutableStateOf<String?>(null) }
    var submittedPrTitleDraft by remember(sessionKey, branchKey) { mutableStateOf<String?>(null) }

    val trackedGitWriteActions = remember(actions?.gitWrite, sessionKey, branchKey) {
        val base = actions?.gitWrite ?: return@remember null
        base.copy(
            onCommit = { key, msg ->
                submittedCommitDraft = msg
                base.onCommit(key, msg)
            },
            onSwitchOrCreateBranch = { key, branch, create ->
                if (create) submittedBranchDraft = branch
                base.onSwitchOrCreateBranch(key, branch, create)
            },
            onCreatePullRequest = { key, title, body, draft ->
                submittedPrTitleDraft = title
                base.onCreatePullRequest(key, title, body, draft)
            },
        )
    }

    LaunchedEffect(filesState?.gitWriteFeedback) {
        when (filesState?.gitWriteFeedback?.noticeKind) {
            SpatialGitWriteNoticeKind.Committed -> {
                if (submittedCommitDraft != null && commitMessage == submittedCommitDraft) {
                    commitMessage = ""
                }
                submittedCommitDraft = null
            }
            SpatialGitWriteNoticeKind.CreatedBranch -> {
                if (submittedBranchDraft != null && newBranchName == submittedBranchDraft) {
                    newBranchName = ""
                }
                submittedBranchDraft = null
            }
            SpatialGitWriteNoticeKind.CreatedPullRequest -> {
                if (submittedPrTitleDraft != null && createPrTitle == submittedPrTitleDraft) {
                    createPrTitle = ""
                    createPrDraft = false
                }
                submittedPrTitleDraft = null
            }
            else -> Unit
        }
    }

    LaunchedEffect(sessionKey, activeTab) {
        when (activeTab) {
            SpatialSessionFilesTab.Changes -> {
                if (filesState == null || (filesState.status == null && !filesState.loading && filesState.error == null)) {
                    actions?.onRefreshChanges?.invoke(sessionKey)
                }
            }
            SpatialSessionFilesTab.Browse -> {
                if (filesState == null ||
                    (filesState.directory == null && !filesState.dirLoading && filesState.dirError == null && !filesState.browseUnavailable)
                ) {
                    actions?.onBrowseDirectory?.invoke(sessionKey, null, false)
                }
            }
            SpatialSessionFilesTab.Transcript -> Unit
        }
    }

    val refreshBusy = when (activeTab) {
        SpatialSessionFilesTab.Changes -> filesState?.loading == true || filesState?.gitWriteBusy == true
        SpatialSessionFilesTab.Browse ->
            if (filesState?.previewPath != null) filesState.previewLoading else filesState?.dirLoading == true
        SpatialSessionFilesTab.Transcript -> false
    }

    val context = LocalContext.current
    val resources = LocalResources.current
    val exportScope = rememberCoroutineScope()
    val userLabel = stringResource(R.string.spacepro_chat_you_label)
    val effectiveTranscriptSpeaker = transcriptSpeaker.ifBlank { stringResource(R.string.spacepro_app_name) }
    val committedTranscriptRows = remember(activeTab, transcriptItems) {
        if (activeTab != SpatialSessionFilesTab.Transcript) {
            emptyList()
        } else {
            projectTranscriptRows(transcriptItems, optimistic = emptyList()).filter { row ->
                when (row) {
                    is TranscriptRow.MessageRow -> row.optimisticStatus == null &&
                        (row.text.isNotBlank() || row.imageCount > 0 || row.imageItemIds.isNotEmpty())
                    is TranscriptRow.ToolGroupRow -> row.steps.isNotEmpty()
                }
            }
        }
    }
    var transcriptExportCopied by remember(sessionKey, hubGeneration) { mutableStateOf(false) }
    var transcriptExportNonce by remember(sessionKey, hubGeneration) { mutableIntStateOf(0) }
    var transcriptExportBusy by remember(sessionKey, hubGeneration) { mutableStateOf(false) }
    val latestSessionKey by rememberUpdatedState(sessionKey)
    val latestHubGen by rememberUpdatedState(hubGeneration)
    LaunchedEffect(transcriptExportCopied, transcriptExportNonce) {
        if (transcriptExportCopied) {
            delay(3_500L)
            transcriptExportCopied = false
        }
    }

    Column(
        modifier = modifier
            .fillMaxSize()
            .padding(horizontal = 20.dp, vertical = 10.dp),
        verticalArrangement = Arrangement.spacedBy(SpatialTokens.GapCozy),
    ) {
        Row(
            modifier = Modifier.fillMaxWidth(),
            verticalAlignment = Alignment.CenterVertically,
            horizontalArrangement = Arrangement.spacedBy(SpatialTokens.GapCozy),
        ) {
            Row(
                modifier = Modifier
                    .adaptiveGlassSurface(fill = palette.controlFill, rim = palette.rimLight, radius = SpatialTokens.PillRadius)
                    .padding(3.dp),
                horizontalArrangement = Arrangement.spacedBy(4.dp),
            ) {
                SpatialSegment(
                    label = stringResource(R.string.spacepro_files_tab_changes),
                    selected = activeTab == SpatialSessionFilesTab.Changes,
                    onClick = { actions?.onSelectTab?.invoke(sessionKey, SpatialSessionFilesTab.Changes) },
                )
                SpatialSegment(
                    label = stringResource(R.string.spacepro_files_tab_browse),
                    selected = activeTab == SpatialSessionFilesTab.Browse,
                    onClick = { actions?.onSelectTab?.invoke(sessionKey, SpatialSessionFilesTab.Browse) },
                )
                SpatialSegment(
                    label = stringResource(R.string.spacepro_files_tab_transcript),
                    selected = activeTab == SpatialSessionFilesTab.Transcript,
                    onClick = { actions?.onSelectTab?.invoke(sessionKey, SpatialSessionFilesTab.Transcript) },
                )
            }
            Box(modifier = Modifier.weight(1f))
            if (activeTab != SpatialSessionFilesTab.Transcript) {
                SpatialGitPillButton(
                    label = stringResource(R.string.spacepro_workbench_refresh),
                    onClick = {
                        when (activeTab) {
                            SpatialSessionFilesTab.Changes -> actions?.onRefreshChanges?.invoke(sessionKey)
                            SpatialSessionFilesTab.Browse -> {
                                val openPreview = filesState?.previewPath
                                if (openPreview != null) {
                                    actions?.onOpenFilePreview?.invoke(sessionKey, openPreview)
                                } else {
                                    actions?.onBrowseDirectory?.invoke(sessionKey, filesState?.browsePath, true)
                                }
                            }
                            SpatialSessionFilesTab.Transcript -> Unit
                        }
                    },
                    enabled = !refreshBusy,
                )
            } else if (committedTranscriptRows.isNotEmpty()) {
                SpatialGitPillButton(
                    label = stringResource(
                        if (transcriptExportCopied) R.string.spacepro_chat_export_copied else R.string.spacepro_chat_export_md_cta,
                    ),
                    selected = transcriptExportCopied,
                    enabled = !transcriptExportBusy,
                    tone = if (transcriptExportCopied) SpatialGitButtonTone.Primary else SpatialGitButtonTone.Neutral,
                    onClick = {
                        if (transcriptExportBusy) return@SpatialGitPillButton
                        val itemsSnapshot = transcriptItems
                        val exportMeta = persona.spacepro.state.SpatialTranscriptExportMeta(
                            title = transcriptTitle,
                            agent = effectiveTranscriptSpeaker,
                            computer = transcriptComputerName,
                            folder = session?.cwd,
                            exported = SpatialTranscriptActionsModel.formatExportUtcTimestamp(Instant.now().toString()),
                        )
                        val exportWords = persona.spacepro.state.SpatialTranscriptExportWords(
                            you = userLabel,
                            persona = resources.getString(R.string.spacepro_chat_export_persona_label),
                            from = { name -> resources.getString(R.string.spacepro_chat_export_from_label, name) },
                            computer = resources.getString(R.string.spacepro_chat_export_computer_label),
                            folder = resources.getString(R.string.spacepro_chat_export_folder_label),
                            agent = resources.getString(R.string.spacepro_chat_export_agent_label),
                            exported = resources.getString(R.string.spacepro_chat_export_exported_label),
                            thinking = resources.getString(R.string.spacepro_chat_export_thinking_label),
                            input = resources.getString(R.string.spacepro_chat_export_input_label),
                            result = resources.getString(R.string.spacepro_chat_export_result_label),
                            error = resources.getString(R.string.spacepro_chat_export_error_label),
                            image = resources.getString(R.string.spacepro_chat_export_image_label),
                            visualization = resources.getString(R.string.spacepro_chat_export_visualization_label),
                            cut = { n -> resources.getString(R.string.spacepro_chat_export_cut_known, n) },
                            cutUnknown = resources.getString(R.string.spacepro_chat_export_truncated_warning),
                            partial = { fromTs -> resources.getString(R.string.spacepro_chat_export_partial_from, fromTs) },
                            partialUnknown = resources.getString(R.string.spacepro_chat_export_partial_warning),
                        )
                        val isPartial = transcriptItemsLoad?.hasOlder == true
                        val clipLabel = resources.getString(R.string.spacepro_chat_export_clip_label)
                        val capturedSessionKey = sessionKey
                        val capturedHubGen = hubGeneration
                        val loadVizMeta = actions?.onLoadExportVisualizationMeta
                        transcriptExportBusy = true
                        exportScope.launch {
                            try {
                                val vizMeta = if (loadVizMeta != null &&
                                    itemsSnapshot.any { it.kind == "unknown" || it.kind == "visualization" }
                                ) {
                                    withContext(Dispatchers.IO) {
                                        loadVizMeta(capturedSessionKey, itemsSnapshot)
                                    }
                                } else {
                                    emptyMap()
                                }
                                val exported = withContext(Dispatchers.Default) {
                                    SpatialTranscriptActionsModel.exportItemsMarkdown(
                                        items = itemsSnapshot,
                                        meta = exportMeta,
                                        words = exportWords,
                                        includeWork = false,
                                        partial = isPartial,
                                        visualizationMetaByItemId = vizMeta,
                                    )
                                }
                                if (latestSessionKey == capturedSessionKey &&
                                    latestHubGen == capturedHubGen &&
                                    exported.isNotBlank() &&
                                    copySensitiveToClipboard(context, clipLabel, exported)
                                ) {
                                    transcriptExportCopied = true
                                    transcriptExportNonce++
                                }
                            } catch (ce: kotlinx.coroutines.CancellationException) {
                                throw ce
                            } catch (_: Throwable) {
                                // Best-effort clipboard export: never crash the pane coroutine scope on malformed content.
                            } finally {
                                if (latestSessionKey == capturedSessionKey && latestHubGen == capturedHubGen) {
                                    transcriptExportBusy = false
                                }
                            }
                        }
                    },
                )
            }
        }

        when (activeTab) {
            SpatialSessionFilesTab.Changes -> SpatialGitChangesBody(
                sessionKey = sessionKey,
                filesState = filesState,
                branchesOpen = branchesOpen,
                onBranchesOpenChange = { branchesOpen = it },
                prOpen = prOpen,
                onPrOpenChange = { prOpen = it },
                commitMessage = commitMessage,
                onCommitMessageChange = { commitMessage = it },
                newBranchName = newBranchName,
                onNewBranchNameChange = { newBranchName = it },
                createPrTitle = createPrTitle,
                onCreatePrTitleChange = { createPrTitle = it },
                createPrDraft = createPrDraft,
                onCreatePrDraftChange = { createPrDraft = it },
                mergeMethod = mergeMethod,
                onMergeMethodChange = { mergeMethodName = it.name },
                onToggleDiff = { path, staged -> actions?.onToggleDiff?.invoke(sessionKey, path, staged) },
                gitWriteActions = trackedGitWriteActions,
                modifier = Modifier.weight(1f).fillMaxWidth(),
            )
            SpatialSessionFilesTab.Browse -> SpatialSessionBrowseBody(
                sessionKey = sessionKey,
                filesState = filesState,
                actions = actions,
                modifier = Modifier.weight(1f).fillMaxWidth(),
            )
            SpatialSessionFilesTab.Transcript -> SpatialTranscriptInspectorBody(
                sessionKey = sessionKey,
                hubGeneration = hubGeneration,
                session = session,
                speakerLabel = effectiveTranscriptSpeaker,
                canSend = transcriptCanSend,
                rawItems = transcriptItems,
                committedRows = committedTranscriptRows,
                itemsLoad = transcriptItemsLoad,
                hasLocalSending = transcriptLocalSending,
                hasLocalQueued = transcriptLocalQueued,
                mutationState = transcriptMutationState,
                onInsertQuoteToDraft = actions?.onInsertQuoteToDraft,
                onLoadOlderTranscript = actions?.onLoadOlderTranscript,
                mutationActions = actions?.transcriptMutations,
                modifier = Modifier.weight(1f).fillMaxWidth(),
            )
        }
    }
}

@OptIn(ExperimentalLayoutApi::class)
@Composable
private fun SpatialGitChangesBody(
    sessionKey: SessionKey,
    filesState: SpatialSessionFilesState?,
    branchesOpen: Boolean,
    onBranchesOpenChange: (Boolean) -> Unit,
    prOpen: Boolean,
    onPrOpenChange: (Boolean) -> Unit,
    commitMessage: String,
    onCommitMessageChange: (String) -> Unit,
    newBranchName: String,
    onNewBranchNameChange: (String) -> Unit,
    createPrTitle: String,
    onCreatePrTitleChange: (String) -> Unit,
    createPrDraft: Boolean,
    onCreatePrDraftChange: (Boolean) -> Unit,
    mergeMethod: SessionGitMergeMethod,
    onMergeMethodChange: (SessionGitMergeMethod) -> Unit,
    onToggleDiff: (path: String, staged: Boolean) -> Unit,
    gitWriteActions: SessionGitWriteActions?,
    modifier: Modifier = Modifier,
) {
    val palette = LocalSpatialPalette.current
    val status = filesState?.status
    val sortedFiles = remember(status?.files) {
        SpatialKnowledgeFilesModel.sortChangedFiles(status?.files.orEmpty())
    }
    val commits = filesState?.commits.orEmpty()
    val canWrite = filesState?.gitWriteSupported == true && gitWriteActions != null
    val changesListState = rememberLazyListState()
    LaunchedEffect(branchesOpen, prOpen) {
        if (branchesOpen || prOpen) {
            changesListState.scrollToItem(0)
        }
    }

    Column(
        modifier = modifier,
        verticalArrangement = Arrangement.spacedBy(SpatialTokens.GapCozy),
    ) {
        val branch = status?.branch?.takeIf(String::isNotBlank)
        if (status != null && (branch != null || status.isRepo)) {
            FlowRow(
                modifier = Modifier.fillMaxWidth(),
                horizontalArrangement = Arrangement.spacedBy(8.dp),
                verticalArrangement = Arrangement.spacedBy(6.dp),
            ) {
                if (branch != null) {
                    WorkbenchTag(label = branch, accent = palette.accent)
                }
                if (status.isRepo) {
                    if (status.ahead > 0) {
                        WorkbenchTag(label = "↑${status.ahead}", accent = palette.unreadText)
                    }
                    if (status.behind > 0) {
                        WorkbenchTag(label = "↓${status.behind}", accent = palette.workingText)
                    }
                    WorkbenchTag(
                        label = stringResource(R.string.spacepro_files_changed_count, sortedFiles.size),
                        accent = PicoTheme.colorScheme.labelSecondary,
                    )
                }
            }
        }

        if (filesState?.loading == true && status == null) {
            WorkbenchEmptyCard(message = stringResource(R.string.spacepro_files_loading))
            return
        }

        val err = filesState?.error
        if (!err.isNullOrBlank()) {
            WorkbenchEmptyCard(message = localizedNotice(err))
            return
        }

        if (status == null || !status.isRepo) {
            WorkbenchEmptyCard(message = stringResource(R.string.spacepro_files_not_repo))
            return
        }

        val activeGitWrite = if (filesState.gitWriteSupported) gitWriteActions else null
        if (activeGitWrite != null) {
            SpatialGitWriteToolbar(
                sessionKey = sessionKey,
                status = status,
                filesState = filesState,
                branchesOpen = branchesOpen,
                prOpen = prOpen,
                onToggleBranches = {
                    val next = !branchesOpen
                    onBranchesOpenChange(next)
                    if (next) {
                        onPrOpenChange(false)
                        activeGitWrite.onLoadBranches(sessionKey)
                        activeGitWrite.onLoadStashes(sessionKey)
                    }
                },
                onTogglePr = {
                    val next = !prOpen
                    onPrOpenChange(next)
                    if (next) {
                        onBranchesOpenChange(false)
                        activeGitWrite.onLoadPullRequest(sessionKey)
                    }
                },
                actions = activeGitWrite,
            )
        }

        val feedback = filesState.gitWriteFeedback
        if (feedback != null && gitWriteActions != null) {
            SpatialGitWriteFeedbackBanner(
                feedback = feedback,
                onDismiss = { gitWriteActions.onDismissFeedback(sessionKey) },
            )
        }

        LazyColumn(
            state = changesListState,
            modifier = Modifier.weight(1f).fillMaxWidth(),
            verticalArrangement = Arrangement.spacedBy(SpatialTokens.GapCozy),
            contentPadding = PaddingValues(bottom = 140.dp),
        ) {
            if (activeGitWrite != null && branchesOpen) {
                item(key = "git_branches_stashes:${sessionKey.sessionId}") {
                    SpatialGitBranchesAndStashesCard(
                        sessionKey = sessionKey,
                        status = status,
                        filesState = filesState,
                        newBranchName = newBranchName,
                        onNewBranchNameChange = onNewBranchNameChange,
                        actions = activeGitWrite,
                    )
                }
            }

            if (activeGitWrite != null && prOpen) {
                item(key = "git_pr_card:${sessionKey.sessionId}") {
                    SpatialGitPullRequestCard(
                        sessionKey = sessionKey,
                        status = status,
                        filesState = filesState,
                        createTitle = createPrTitle,
                        onCreateTitleChange = onCreatePrTitleChange,
                        createDraft = createPrDraft,
                        onCreateDraftChange = onCreatePrDraftChange,
                        mergeMethod = mergeMethod,
                        onMergeMethodChange = onMergeMethodChange,
                        actions = activeGitWrite,
                    )
                }
            }

            if (activeGitWrite != null &&
                (sortedFiles.isNotEmpty() || SpatialGitWriteModel.stagedFileCount(status) > 0)
            ) {
                item(key = "git_commit_composer:${sessionKey.sessionId}") {
                    SpatialGitCommitComposerCard(
                        sessionKey = sessionKey,
                        status = status,
                        filesState = filesState,
                        commitMessage = commitMessage,
                        onCommitMessageChange = onCommitMessageChange,
                        actions = activeGitWrite,
                    )
                }
            }

            if (sortedFiles.isEmpty()) {
                item(key = "git_clean:${sessionKey.sessionId}") {
                    WorkbenchEmptyCard(message = stringResource(R.string.spacepro_files_working_tree_clean))
                }
            } else {
                items(sortedFiles, key = { it.path }) { file ->
                    val expanded = filesState.selectedDiffPath == file.path
                    val currentStaged = if (expanded) filesState.selectedDiffStaged else (file.staged && !file.unstaged)
                    val toggleExpanded: () -> Unit = {
                        onToggleDiff(file.path, currentStaged)
                    }
                    GitChangedFileCard(
                        file = file,
                        expanded = expanded,
                        stagedSelected = currentStaged,
                        diffLoading = expanded && filesState.diffLoading,
                        diffText = if (expanded) filesState.selectedDiff?.diff else null,
                        truncated = expanded && filesState.selectedDiff?.truncated == true,
                        canStage = canWrite,
                        stageBusy = filesState.gitWriteBusy || filesState.loading,
                        onToggleExpanded = toggleExpanded,
                        onSelectStagedSide = { staged -> onToggleDiff(file.path, staged) },
                        onToggleStage = { unstage ->
                            gitWriteActions?.onStageFiles?.invoke(sessionKey, listOf(file.path), unstage)
                        },
                    )
                }
            }

            if (commits.isNotEmpty()) {
                item(key = "git_commits_header") {
                    Text(
                        text = stringResource(R.string.spacepro_files_recent_commits),
                        style = spatialMetaStyle().copy(fontWeight = FontWeight.SemiBold),
                        color = PicoTheme.colorScheme.labelSecondary,
                        modifier = Modifier.padding(top = 6.dp),
                    )
                }
                items(commits.take(8), key = { "commit:${it.hash}" }) { commit ->
                    Row(
                        modifier = Modifier
                            .fillMaxWidth()
                            .readingSurface(fill = palette.readingInset)
                            .border(1.dp, palette.subtleBorder, RoundedCornerShape(SpatialTokens.CardRadius))
                            .padding(horizontal = 16.dp, vertical = 12.dp),
                        verticalAlignment = Alignment.CenterVertically,
                        horizontalArrangement = Arrangement.spacedBy(12.dp),
                    ) {
                        Text(
                            text = commit.short.ifBlank { commit.hash.take(8) },
                            style = spatialMetaStyle().copy(fontFamily = FontFamily.Monospace, fontWeight = FontWeight.SemiBold),
                            color = palette.accent,
                            maxLines = 1,
                        )
                        Column(
                            modifier = Modifier.weight(1f),
                            verticalArrangement = Arrangement.spacedBy(2.dp),
                        ) {
                            Text(
                                text = commit.subject.ifBlank { commit.hash },
                                style = spatialBodyStyle(),
                                color = PicoTheme.colorScheme.labelPrimary,
                                maxLines = 1,
                                overflow = TextOverflow.Ellipsis,
                            )
                            val meta = listOfNotNull(
                                commit.author.takeIf(String::isNotBlank),
                                commit.date?.take(10)?.takeIf(String::isNotBlank),
                            ).joinToString(" · ")
                            if (meta.isNotEmpty()) {
                                Text(
                                    text = meta,
                                    style = spatialMetaStyle(),
                                    color = PicoTheme.colorScheme.labelTertiary,
                                    maxLines = 1,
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
private fun SpatialSessionBrowseBody(
    sessionKey: SessionKey,
    filesState: SpatialSessionFilesState?,
    actions: SessionFilesActions?,
    modifier: Modifier = Modifier,
) {
    val openPreviewPath = filesState?.previewPath
    if (openPreviewPath != null) {
        SpatialFilePreviewPane(
            sessionKey = sessionKey,
            previewPath = openPreviewPath,
            filesState = filesState,
            onBack = { actions?.onCloseFilePreview?.invoke(sessionKey) },
            onRetry = { actions?.onOpenFilePreview?.invoke(sessionKey, openPreviewPath) },
            modifier = modifier,
        )
        return
    }

    val palette = LocalSpatialPalette.current
    val directory = filesState?.directory
    val currentPath = directory?.path?.takeIf(String::isNotBlank) ?: filesState?.browsePath.orEmpty()
    val browseRoot = filesState?.browseRootPath.orEmpty()
    val crumbs = remember(browseRoot, currentPath) {
        SpatialKnowledgeFilesModel.breadcrumbSegments(browseRoot, currentPath)
    }
    val parentPath = remember(currentPath) {
        SpatialKnowledgeFilesModel.parentRemotePath(currentPath)
    }
    val outsideSessionRoot = remember(browseRoot, currentPath) {
        browseRoot.isNotEmpty() && currentPath.isNotEmpty() &&
            !SpatialKnowledgeFilesModel.isWithinRemotePath(currentPath, browseRoot)
    }
    val sortedEntries = remember(directory?.entries) {
        SpatialKnowledgeFilesModel.sortDirectoryEntries(directory?.entries.orEmpty())
    }
    val crumbScrollState = rememberScrollState()
    LaunchedEffect(crumbs.size, currentPath) {
        crumbScrollState.scrollTo(crumbScrollState.maxValue)
    }

    Column(
        modifier = modifier,
        verticalArrangement = Arrangement.spacedBy(SpatialTokens.GapCozy),
    ) {
        // Breadcrumb bar + Up button
        if (crumbs.isNotEmpty() || parentPath != null) {
            Row(
                modifier = Modifier.fillMaxWidth(),
                verticalAlignment = Alignment.CenterVertically,
                horizontalArrangement = Arrangement.spacedBy(SpatialTokens.GapCozy),
            ) {
                Row(
                    modifier = Modifier
                        .weight(1f)
                        .horizontalScroll(crumbScrollState),
                    verticalAlignment = Alignment.CenterVertically,
                    horizontalArrangement = Arrangement.spacedBy(6.dp),
                ) {
                    if (outsideSessionRoot) {
                        BreadcrumbChip(
                            label = stringResource(R.string.spacepro_files_browse_root),
                            isLeaf = false,
                            onClick = { actions?.onBrowseDirectory?.invoke(sessionKey, browseRoot, false) },
                        )
                        Text(
                            text = "·",
                            style = spatialMetaStyle(),
                            color = palette.tertiaryInk,
                        )
                    }
                    crumbs.forEachIndexed { index, (label, crumbPath) ->
                        if (index > 0) {
                            Text(
                                text = "/",
                                style = spatialMetaStyle(),
                                color = palette.tertiaryInk,
                            )
                        }
                        val isLeaf = index == crumbs.lastIndex
                        BreadcrumbChip(
                            label = label,
                            isLeaf = isLeaf,
                            onClick = {
                                if (!isLeaf) {
                                    actions?.onBrowseDirectory?.invoke(sessionKey, crumbPath, false)
                                }
                            },
                        )
                    }
                }
                val canNavigateUp = parentPath != null && filesState?.dirLoading != true
                SpatialGitPillButton(
                    label = stringResource(R.string.spacepro_files_browse_up),
                    onClick = { actions?.onNavigateUp?.invoke(sessionKey) },
                    enabled = canNavigateUp,
                )
            }
        }

        // Spatial file search bar (zero autoFocus)
        val findQuery = filesState?.findQuery.orEmpty()
        val searchPlaceholder = stringResource(R.string.spacepro_files_browse_search_placeholder)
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
                if (findQuery.isEmpty()) {
                    Text(
                        text = searchPlaceholder,
                        style = spatialBodyStyle(),
                        color = palette.secondaryInk,
                        maxLines = 1,
                        overflow = TextOverflow.Ellipsis,
                    )
                }
                BasicTextField(
                    value = findQuery,
                    onValueChange = { actions?.onUpdateFileSearch?.invoke(sessionKey, it) },
                    singleLine = true,
                    textStyle = spatialBodyStyle().copy(color = palette.primaryInk),
                    cursorBrush = SolidColor(palette.accent),
                    keyboardOptions = KeyboardOptions(imeAction = ImeAction.Search),
                    modifier = Modifier
                        .fillMaxWidth()
                        .semantics { contentDescription = searchPlaceholder },
                )
            }
            if (findQuery.isNotEmpty()) {
                Button(
                    onClick = { actions?.onUpdateFileSearch?.invoke(sessionKey, "") },
                    size = ButtonDefaults.Regular,
                    modifier = Modifier.spatialCompactHitTarget(),
                    colors = ButtonDefaults.buttonColors(
                        containerColor = palette.controlFill,
                        contentColor = palette.primaryInk,
                    ),
                ) {
                    Text(
                        text = stringResource(R.string.spacepro_files_browse_search_clear),
                        style = spatialMetaStyle(),
                        maxLines = 1,
                    )
                }
            }
        }

        // Search results mode vs Directory listing mode
        if (findQuery.isNotBlank()) {
            val findResults = filesState?.findResults.orEmpty()
            val findRoot = filesState?.findRootPath?.takeIf(String::isNotBlank) ?: currentPath
            val localDirNames = remember(filesState?.findFallbackLocalOnly, directory?.entries) {
                if (filesState?.findFallbackLocalOnly == true) {
                    directory?.entries.orEmpty().filter { it.dir }.mapTo(hashSetOf()) { it.name }
                } else {
                    emptySet()
                }
            }

            if (filesState?.findLoading == true && findResults.isEmpty()) {
                WorkbenchEmptyCard(message = stringResource(R.string.spacepro_files_browse_searching))
                return
            }
            val findErr = filesState?.findError
            if (!findErr.isNullOrBlank()) {
                WorkbenchEmptyCard(message = localizedNotice(findErr))
                return
            }

            FlowRow(
                modifier = Modifier.fillMaxWidth(),
                horizontalArrangement = Arrangement.spacedBy(8.dp),
                verticalArrangement = Arrangement.spacedBy(6.dp),
            ) {
                WorkbenchTag(
                    label = pluralStringResource(
                        R.plurals.spacepro_files_browse_search_matches,
                        findResults.size,
                        findResults.size,
                    ),
                    accent = palette.accent,
                )
                if (filesState?.findFallbackLocalOnly == true) {
                    WorkbenchTag(
                        label = stringResource(R.string.spacepro_files_browse_search_local_only),
                        accent = palette.workingText,
                    )
                }
                if (filesState?.findTruncated == true) {
                    WorkbenchTag(
                        label = stringResource(R.string.spacepro_files_browse_search_truncated),
                        accent = palette.workingText,
                    )
                }
            }

            LazyColumn(
                modifier = Modifier.weight(1f).fillMaxWidth(),
                verticalArrangement = Arrangement.spacedBy(SpatialTokens.GapMin),
                contentPadding = PaddingValues(bottom = 112.dp),
            ) {
                if (findResults.isEmpty()) {
                    item(key = "find_empty") {
                        WorkbenchEmptyCard(message = stringResource(R.string.spacepro_files_browse_search_empty))
                    }
                } else {
                    items(findResults, key = { "find:$it" }) { relPath ->
                        val isLocalDir = relPath in localDirNames
                        val resolved = SpatialKnowledgeFilesModel.resolveRelativeFindPath(findRoot, relPath)
                        SearchFileResultRow(
                            relativePath = relPath,
                            isDir = isLocalDir,
                            enabled = resolved != null,
                            onClick = {
                                if (resolved != null) {
                                    if (isLocalDir) {
                                        actions?.onBrowseDirectory?.invoke(sessionKey, resolved, false)
                                    } else {
                                        actions?.onOpenFilePreview?.invoke(sessionKey, resolved)
                                    }
                                }
                            },
                        )
                    }
                }
            }
            return
        }

        if (filesState?.dirLoading == true && directory == null) {
            WorkbenchEmptyCard(message = stringResource(R.string.spacepro_files_browse_loading))
            return
        }

        val dirErr = filesState?.dirError
        if (!dirErr.isNullOrBlank()) {
            Column(verticalArrangement = Arrangement.spacedBy(SpatialTokens.GapCozy)) {
                WorkbenchEmptyCard(message = localizedNotice(dirErr))
                Button(
                    onClick = { actions?.onBrowseDirectory?.invoke(sessionKey, filesState.browsePath, true) },
                    size = ButtonDefaults.Regular,
                    modifier = Modifier.spatialCompactHitTarget(),
                    colors = ButtonDefaults.buttonColors(
                        containerColor = palette.controlFill,
                        contentColor = palette.primaryInk,
                    ),
                ) {
                    Text(
                        text = stringResource(R.string.spacepro_retry),
                        style = spatialMetaStyle(),
                        maxLines = 1,
                    )
                }
            }
            return
        }

        if (filesState?.browseUnavailable == true || directory == null) {
            WorkbenchEmptyCard(message = stringResource(R.string.spacepro_files_browse_unavailable))
            return
        }

        LazyColumn(
            modifier = Modifier.weight(1f).fillMaxWidth(),
            verticalArrangement = Arrangement.spacedBy(SpatialTokens.GapMin),
            contentPadding = PaddingValues(bottom = 112.dp),
        ) {
            if (sortedEntries.isEmpty()) {
                item(key = "dir_empty") {
                    WorkbenchEmptyCard(message = stringResource(R.string.spacepro_files_browse_empty))
                }
            } else {
                items(sortedEntries, key = { "entry:${it.name}" }) { entry ->
                    val resolved = SpatialKnowledgeFilesModel.resolveEntryPath(currentPath, entry.name)
                    DirectoryEntryRow(
                        entry = entry,
                        enabled = !entry.linkBroken && resolved != null,
                        onClick = {
                            if (resolved != null && !entry.linkBroken) {
                                if (entry.dir) {
                                    actions?.onBrowseDirectory?.invoke(sessionKey, resolved, false)
                                } else {
                                    actions?.onOpenFilePreview?.invoke(sessionKey, resolved)
                                }
                            }
                        },
                    )
                }
            }

            if (directory.truncated) {
                item(key = "dir_truncated") {
                    Text(
                        text = stringResource(R.string.spacepro_files_browse_truncated),
                        style = spatialMetaStyle(),
                        color = palette.workingText,
                        modifier = Modifier.padding(top = 6.dp),
                    )
                }
            }
        }
    }
}

@Composable
private fun BreadcrumbChip(
    label: String,
    isLeaf: Boolean,
    onClick: () -> Unit,
) {
    val palette = LocalSpatialPalette.current
    val fill = if (isLeaf) palette.accent.copy(alpha = if (palette.isDark) 0.22f else 0.14f) else palette.controlFill
    val textColor = if (isLeaf) palette.strongAccentInk else palette.primaryInk
    Box(
        modifier = Modifier
            .defaultMinSize(minHeight = SpatialTokens.CompactHitMin)
            .clip(RoundedCornerShape(SpatialTokens.PillRadius))
            .background(fill)
            .spatialControlFocus(SpatialTokens.PillRadius)
            .spatialHoverEffect()
            .clickable(enabled = !isLeaf, role = Role.Button, onClick = onClick)
            .padding(horizontal = 14.dp, vertical = 10.dp),
        contentAlignment = Alignment.Center,
    ) {
        Text(
            text = label,
            style = spatialMetaStyle().copy(
                fontFamily = FontFamily.Monospace,
                fontWeight = if (isLeaf) FontWeight.SemiBold else FontWeight.Medium,
            ),
            color = textColor,
            maxLines = 1,
            overflow = TextOverflow.Ellipsis,
        )
    }
}

@Composable
private fun DirectoryEntryRow(
    entry: SessionFileEntry,
    enabled: Boolean,
    onClick: () -> Unit,
) {
    val palette = LocalSpatialPalette.current
    val badgeText = when {
        entry.dir -> stringResource(R.string.spacepro_files_browse_dir_badge)
        entry.symlink -> stringResource(R.string.spacepro_files_browse_link_badge)
        else -> {
            val ext = entry.name.substringAfterLast('.', "").uppercase(Locale.ROOT)
            if (ext.isNotEmpty() && ext != entry.name.uppercase(Locale.ROOT) && ext.length <= 5) {
                ext
            } else {
                stringResource(R.string.spacepro_files_browse_file_badge)
            }
        }
    }
    val badgeColor = when {
        entry.linkBroken -> palette.dangerAccent
        entry.dir -> palette.accent
        entry.symlink -> palette.workingText
        else -> palette.secondaryInk
    }
    val badgeFill = when {
        entry.dir -> palette.accent.copy(alpha = if (palette.isDark) 0.22f else 0.14f)
        else -> palette.controlFill
    }

    Row(
        modifier = Modifier
            .fillMaxWidth()
            .defaultMinSize(minHeight = SpatialTokens.CompactHitMin)
            .readingSurface(fill = palette.readingInset)
            .border(1.dp, palette.subtleBorder, RoundedCornerShape(SpatialTokens.CardRadius))
            .spatialControlFocus(SpatialTokens.CardRadius)
            .spatialHoverEffect()
            .clickable(enabled = enabled, role = Role.Button, onClick = onClick)
            .padding(horizontal = 16.dp, vertical = 12.dp),
        verticalAlignment = Alignment.CenterVertically,
        horizontalArrangement = Arrangement.spacedBy(12.dp),
    ) {
        Text(
            text = badgeText,
            style = spatialMetaStyle().copy(fontFamily = FontFamily.Monospace, fontWeight = FontWeight.SemiBold),
            color = badgeColor,
            maxLines = 1,
            modifier = Modifier
                .clip(RoundedCornerShape(6.dp))
                .background(badgeFill)
                .padding(horizontal = 8.dp, vertical = 3.dp),
        )
        Column(
            modifier = Modifier.weight(1f),
            verticalArrangement = Arrangement.spacedBy(2.dp),
        ) {
            Text(
                text = entry.name,
                style = spatialBodyStyle().copy(
                    fontFamily = if (entry.dir) FontFamily.Default else FontFamily.Monospace,
                    fontWeight = if (entry.dir) FontWeight.SemiBold else FontWeight.Normal,
                ),
                color = if (entry.linkBroken) palette.dangerAccent else palette.primaryInk,
                maxLines = 1,
                overflow = TextOverflow.Ellipsis,
            )
            if (entry.linkBroken) {
                Text(
                    text = stringResource(R.string.spacepro_files_browse_broken_link),
                    style = spatialMetaStyle(),
                    color = palette.dangerAccent,
                    maxLines = 1,
                    overflow = TextOverflow.Ellipsis,
                )
            } else if (entry.symlink && !entry.linkTarget.isNullOrBlank()) {
                Text(
                    text = "→ ${entry.linkTarget}",
                    style = spatialMetaStyle().copy(fontFamily = FontFamily.Monospace),
                    color = palette.secondaryInk,
                    maxLines = 1,
                    overflow = TextOverflow.Ellipsis,
                )
            }
        }
        Text(
            text = if (entry.dir) "›" else SpatialKnowledgeFilesModel.formatFileSize(entry.size),
            style = spatialMetaStyle().copy(fontFamily = FontFamily.Monospace),
            color = palette.secondaryInk,
            maxLines = 1,
        )
    }
}

@Composable
private fun SearchFileResultRow(
    relativePath: String,
    isDir: Boolean,
    enabled: Boolean,
    onClick: () -> Unit,
) {
    val palette = LocalSpatialPalette.current
    val base = relativePath.substringAfterLast('/').substringAfterLast('\\')
    val parent = relativePath.removeSuffix(base).trimEnd('/', '\\')
    Row(
        modifier = Modifier
            .fillMaxWidth()
            .defaultMinSize(minHeight = SpatialTokens.CompactHitMin)
            .readingSurface(fill = palette.readingInset)
            .border(1.dp, palette.subtleBorder, RoundedCornerShape(SpatialTokens.CardRadius))
            .spatialControlFocus(SpatialTokens.CardRadius)
            .spatialHoverEffect()
            .clickable(enabled = enabled, role = Role.Button, onClick = onClick)
            .padding(horizontal = 16.dp, vertical = 12.dp),
        verticalAlignment = Alignment.CenterVertically,
        horizontalArrangement = Arrangement.spacedBy(12.dp),
    ) {
        if (isDir) {
            Text(
                text = stringResource(R.string.spacepro_files_browse_dir_badge),
                style = spatialMetaStyle().copy(fontFamily = FontFamily.Monospace, fontWeight = FontWeight.SemiBold),
                color = palette.accent,
                maxLines = 1,
                modifier = Modifier
                    .clip(RoundedCornerShape(6.dp))
                    .background(palette.accent.copy(alpha = if (palette.isDark) 0.22f else 0.14f))
                    .padding(horizontal = 8.dp, vertical = 3.dp),
            )
        }
        Column(
            modifier = Modifier.weight(1f),
            verticalArrangement = Arrangement.spacedBy(2.dp),
        ) {
            Text(
                text = base.ifEmpty { relativePath },
                style = spatialBodyStyle().copy(fontFamily = FontFamily.Monospace, fontWeight = FontWeight.SemiBold),
                color = palette.primaryInk,
                maxLines = 1,
                overflow = TextOverflow.Ellipsis,
            )
            if (parent.isNotEmpty()) {
                Text(
                    text = parent,
                    style = spatialMetaStyle().copy(fontFamily = FontFamily.Monospace),
                    color = palette.secondaryInk,
                    maxLines = 1,
                    overflow = TextOverflow.Ellipsis,
                )
            }
        }
    }
}

@OptIn(ExperimentalLayoutApi::class)
@Composable
private fun SpatialFilePreviewPane(
    sessionKey: SessionKey,
    previewPath: String,
    filesState: SpatialSessionFilesState,
    onBack: () -> Unit,
    onRetry: () -> Unit,
    modifier: Modifier = Modifier,
) {
    val palette = LocalSpatialPalette.current
    val context = LocalContext.current
    val confirmHaptic = rememberSpatialConfirmHaptic()
    val playSound = rememberSpatialAudioFeedback()
    val content = filesState.previewContent
    val rawText = content?.text
    val isMarkdown = remember(previewPath) { SpatialKnowledgeFilesModel.isMarkdownPath(previewPath) }
    val canCopy = isMarkdown &&
        !filesState.previewLoading &&
        !filesState.previewBinary &&
        !filesState.previewTooLarge &&
        !rawText.isNullOrEmpty()
    var copied by remember(sessionKey, previewPath) { mutableStateOf(false) }
    LaunchedEffect(copied) {
        if (copied) {
            delay(1_800L)
            copied = false
        }
    }

    val renderedPreview = remember(previewPath, rawText, filesState.previewBinary) {
        if (rawText != null && !filesState.previewBinary) {
            SpatialKnowledgeFilesModel.wrapFilePreviewAsMarkdown(previewPath, rawText)
        } else {
            null
        }
    }
    val displayName = content?.name?.takeIf(String::isNotBlank)
        ?: SpatialKnowledgeFilesModel.pathBasename(previewPath).ifBlank { previewPath }

    Column(
        modifier = modifier,
        verticalArrangement = Arrangement.spacedBy(SpatialTokens.GapCozy),
    ) {
        Row(
            modifier = Modifier.fillMaxWidth(),
            verticalAlignment = Alignment.CenterVertically,
            horizontalArrangement = Arrangement.spacedBy(SpatialTokens.GapCozy),
        ) {
            Button(
                onClick = onBack,
                size = ButtonDefaults.Regular,
                modifier = Modifier.spatialCompactHitTarget(),
                colors = ButtonDefaults.buttonColors(
                    containerColor = palette.controlFill,
                    contentColor = palette.primaryInk,
                ),
            ) {
                Text(
                    text = stringResource(R.string.spacepro_web_back),
                    style = spatialMetaStyle(),
                    maxLines = 1,
                )
            }
            Column(
                modifier = Modifier.weight(1f),
                verticalArrangement = Arrangement.spacedBy(2.dp),
            ) {
                Text(
                    text = displayName,
                    style = spatialSubtitleStyle(),
                    color = palette.primaryInk,
                    maxLines = 1,
                    overflow = TextOverflow.Ellipsis,
                )
                Text(
                    text = previewPath,
                    style = spatialMetaStyle().copy(fontFamily = FontFamily.Monospace),
                    color = palette.secondaryInk,
                    maxLines = 1,
                    overflow = TextOverflow.Ellipsis,
                )
            }
            if (canCopy) {
                val textToCopy = rawText.orEmpty()
                val filePreviewClipLabel = stringResource(R.string.spacepro_file_preview_copy_clip_label)
                Button(
                    onClick = {
                        val plain = SpatialKnowledgeFilesModel.formatPreviewCopyText(textToCopy)
                        if (copySensitiveToClipboard(context, filePreviewClipLabel, plain)) {
                            confirmHaptic()
                            playSound(SpatialSoundCue.Success)
                            copied = true
                        }
                    },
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
        }

        if (content != null) {
            val truncated = content.truncated || renderedPreview?.second == true
            FlowRow(
                modifier = Modifier.fillMaxWidth(),
                horizontalArrangement = Arrangement.spacedBy(8.dp),
                verticalArrangement = Arrangement.spacedBy(6.dp),
            ) {
                WorkbenchTag(
                    label = SpatialKnowledgeFilesModel.formatFileSize(content.size),
                    accent = palette.secondaryInk,
                )
                content.mime?.takeIf(String::isNotBlank)?.let { mime ->
                    WorkbenchTag(label = mime, accent = palette.accent)
                }
                if (truncated) {
                    WorkbenchTag(
                        label = stringResource(R.string.spacepro_files_preview_truncated),
                        accent = palette.workingText,
                    )
                }
            }
        }

        when {
            filesState.previewLoading -> {
                WorkbenchEmptyCard(message = stringResource(R.string.spacepro_files_preview_loading))
            }
            filesState.previewTooLarge -> {
                WorkbenchEmptyCard(message = stringResource(R.string.spacepro_files_preview_too_large))
            }
            !filesState.previewError.isNullOrBlank() -> {
                Column(verticalArrangement = Arrangement.spacedBy(SpatialTokens.GapCozy)) {
                    WorkbenchEmptyCard(message = localizedNotice(filesState.previewError))
                    Button(
                        onClick = onRetry,
                        size = ButtonDefaults.Regular,
                        modifier = Modifier.spatialCompactHitTarget(),
                        colors = ButtonDefaults.buttonColors(
                            containerColor = palette.controlFill,
                            contentColor = palette.primaryInk,
                        ),
                    ) {
                        Text(
                            text = stringResource(R.string.spacepro_retry),
                            style = spatialMetaStyle(),
                            maxLines = 1,
                        )
                    }
                }
            }
            filesState.previewBinary -> {
                WorkbenchEmptyCard(message = stringResource(R.string.spacepro_files_preview_binary))
            }
            rawText.isNullOrEmpty() -> {
                WorkbenchEmptyCard(message = stringResource(R.string.spacepro_files_preview_empty))
            }
            renderedPreview != null -> {
                val (markdownBody, clipped) = renderedPreview
                val truncated = content.truncated || clipped
                LazyColumn(
                    modifier = Modifier.weight(1f).fillMaxWidth(),
                    verticalArrangement = Arrangement.spacedBy(SpatialTokens.GapCozy),
                    contentPadding = PaddingValues(bottom = 112.dp),
                ) {
                    item(key = "preview_body:$previewPath") {
                        if (isMarkdown) {
                            Column(
                                modifier = Modifier
                                    .fillMaxWidth()
                                    .readingSurface(fill = palette.readingInset)
                                    .border(1.dp, palette.subtleBorder, RoundedCornerShape(SpatialTokens.CardRadius))
                                    .padding(16.dp),
                                verticalArrangement = Arrangement.spacedBy(SpatialTokens.GapCozy),
                            ) {
                                SpatialMarkdownText(markdown = markdownBody)
                                if (truncated) {
                                    Text(
                                        text = stringResource(R.string.spacepro_files_preview_truncated),
                                        style = spatialMetaStyle(),
                                        color = palette.workingText,
                                    )
                                }
                            }
                        } else {
                            Column(
                                modifier = Modifier.fillMaxWidth(),
                                verticalArrangement = Arrangement.spacedBy(SpatialTokens.GapCozy),
                            ) {
                                SpatialMarkdownText(markdown = markdownBody)
                                if (truncated) {
                                    Text(
                                        text = stringResource(R.string.spacepro_files_preview_truncated),
                                        style = spatialMetaStyle(),
                                        color = palette.workingText,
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
private fun GitChangedFileCard(
    file: SessionGitFile,
    expanded: Boolean,
    stagedSelected: Boolean,
    diffLoading: Boolean,
    diffText: String?,
    truncated: Boolean,
    canStage: Boolean = false,
    stageBusy: Boolean = false,
    onToggleExpanded: () -> Unit,
    onSelectStagedSide: (Boolean) -> Unit,
    onToggleStage: (unstage: Boolean) -> Unit = {},
) {
    val palette = LocalSpatialPalette.current
    val toggleExpanded: () -> Unit = onToggleExpanded
    val fileStageState = SpatialGitWriteModel.stageState(file)
    val isFullyStaged = fileStageState == SpatialGitStageState.All
    val statusColor = when {
        file.conflicted -> palette.dangerAccent
        file.letter == "D" -> palette.dangerAccent
        file.untracked || file.letter == "A" -> palette.unreadText
        file.staged -> palette.accent
        else -> palette.workingText
    }
    Column(
        modifier = Modifier
            .fillMaxWidth()
            .defaultMinSize(minHeight = SpatialTokens.CompactHitMin)
            .readingSurface(fill = palette.readingInset)
            .border(1.dp, palette.subtleBorder, RoundedCornerShape(SpatialTokens.CardRadius))
            .spatialControlFocus(SpatialTokens.CardRadius)
            .spatialHoverEffect()
            .clickable(role = Role.Button, onClick = toggleExpanded)
            .padding(horizontal = 16.dp, vertical = 14.dp),
        verticalArrangement = Arrangement.spacedBy(10.dp),
    ) {
        Row(
            modifier = Modifier.fillMaxWidth(),
            verticalAlignment = Alignment.CenterVertically,
            horizontalArrangement = Arrangement.spacedBy(10.dp),
        ) {
            Text(
                text = file.letter,
                style = spatialMetaStyle().copy(fontFamily = FontFamily.Monospace, fontWeight = FontWeight.Bold),
                color = statusColor,
                modifier = Modifier
                    .clip(RoundedCornerShape(6.dp))
                    .background(palette.controlFill)
                    .padding(horizontal = 8.dp, vertical = 3.dp),
            )
            Text(
                text = file.path,
                style = spatialMetaStyle().copy(fontFamily = FontFamily.Monospace),
                color = PicoTheme.colorScheme.labelPrimary,
                maxLines = 1,
                overflow = TextOverflow.Ellipsis,
                modifier = Modifier.weight(1f),
            )
            if (file.binary) {
                Text(
                    text = stringResource(R.string.spacepro_files_binary),
                    style = spatialMetaStyle(),
                    color = PicoTheme.colorScheme.labelTertiary,
                    maxLines = 1,
                )
            } else if (file.added > 0 || file.deleted > 0) {
                Row(horizontalArrangement = Arrangement.spacedBy(6.dp)) {
                    if (file.added > 0) {
                        Text(
                            text = "+${file.added}",
                            style = spatialMetaStyle().copy(fontFamily = FontFamily.Monospace, fontWeight = FontWeight.SemiBold),
                            color = palette.positiveText,
                            maxLines = 1,
                        )
                    }
                    if (file.deleted > 0) {
                        Text(
                            text = "-${file.deleted}",
                            style = spatialMetaStyle().copy(fontFamily = FontFamily.Monospace, fontWeight = FontWeight.SemiBold),
                            color = palette.dangerAccent,
                            maxLines = 1,
                        )
                    }
                }
            }
            if (canStage) {
                SpatialGitPillButton(
                    label = stringResource(
                        if (isFullyStaged) R.string.spacepro_git_unstage else R.string.spacepro_git_stage,
                    ),
                    onClick = { onToggleStage(isFullyStaged) },
                    enabled = !stageBusy,
                )
            }
        }

        if (expanded) {
            if (file.staged && file.unstaged) {
                Row(
                    modifier = Modifier
                        .adaptiveGlassSurface(fill = palette.controlFill, rim = palette.rimLight, radius = SpatialTokens.PillRadius)
                        .padding(3.dp),
                    horizontalArrangement = Arrangement.spacedBy(4.dp),
                ) {
                    SpatialSegment(
                        label = stringResource(R.string.spacepro_files_diff_unstaged),
                        selected = !stagedSelected,
                        onClick = { if (stagedSelected) onSelectStagedSide(false) },
                    )
                    SpatialSegment(
                        label = stringResource(R.string.spacepro_files_diff_staged),
                        selected = stagedSelected,
                        onClick = { if (!stagedSelected) onSelectStagedSide(true) },
                    )
                }
            }
            when {
                diffLoading -> Text(
                    text = stringResource(R.string.spacepro_files_diff_loading),
                    style = spatialMetaStyle(),
                    color = PicoTheme.colorScheme.labelSecondary,
                )
                file.binary -> Text(
                    text = stringResource(R.string.spacepro_files_binary_preview_unavailable),
                    style = spatialMetaStyle(),
                    color = PicoTheme.colorScheme.labelSecondary,
                )
                diffText.isNullOrBlank() -> Text(
                    text = stringResource(R.string.spacepro_files_diff_empty),
                    style = spatialMetaStyle(),
                    color = PicoTheme.colorScheme.labelSecondary,
                )
                else -> {
                    val fenced = remember(diffText) {
                        SpatialKnowledgeFilesModel.wrapDiffAsMarkdownFence(diffText)
                    }
                    SpatialMarkdownText(markdown = fenced)
                    if (truncated) {
                        Text(
                            text = stringResource(R.string.spacepro_files_diff_truncated),
                            style = spatialMetaStyle(),
                            color = palette.workingText,
                        )
                    }
                }
            }
        }
    }
}
