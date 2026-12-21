package persona.spacepro.ui

import android.content.ClipData
import android.content.ClipboardManager
import android.content.Context
import android.view.View
import androidx.compose.animation.Crossfade
import androidx.compose.animation.core.tween
import androidx.compose.foundation.background
import androidx.compose.foundation.clickable
import androidx.compose.foundation.focusable
import androidx.compose.foundation.layout.Arrangement
import androidx.compose.foundation.layout.Box
import androidx.compose.foundation.layout.Column
import androidx.compose.foundation.layout.ColumnScope
import androidx.compose.foundation.layout.ExperimentalLayoutApi
import androidx.compose.foundation.layout.FlowRow
import androidx.compose.foundation.layout.Row
import androidx.compose.foundation.layout.Spacer
import androidx.compose.foundation.layout.defaultMinSize
import androidx.compose.foundation.layout.fillMaxSize
import androidx.compose.foundation.layout.fillMaxWidth
import androidx.compose.foundation.layout.height
import androidx.compose.foundation.layout.heightIn
import androidx.compose.foundation.layout.padding
import androidx.compose.foundation.layout.size
import androidx.compose.foundation.layout.width
import androidx.compose.foundation.lazy.LazyColumn
import androidx.compose.foundation.lazy.itemsIndexed
import androidx.compose.foundation.lazy.rememberLazyListState
import androidx.compose.foundation.rememberScrollState
import androidx.compose.foundation.shape.RoundedCornerShape
import androidx.compose.foundation.verticalScroll
import androidx.compose.runtime.Composable
import androidx.compose.runtime.DisposableEffect
import androidx.compose.runtime.LaunchedEffect
import androidx.compose.runtime.collectAsState
import androidx.compose.runtime.derivedStateOf
import androidx.compose.runtime.getValue
import androidx.compose.runtime.mutableStateOf
import androidx.compose.runtime.remember
import androidx.compose.runtime.setValue
import androidx.compose.ui.Alignment
import androidx.compose.ui.Modifier
import androidx.compose.ui.draw.clip
import androidx.compose.ui.focus.FocusRequester
import androidx.compose.ui.focus.focusRequester
import androidx.compose.ui.graphics.Color
import androidx.compose.ui.input.key.KeyEventType
import androidx.compose.ui.input.key.onPreviewKeyEvent
import androidx.compose.ui.input.key.type
import androidx.compose.ui.layout.onSizeChanged
import androidx.compose.ui.platform.LocalContext
import androidx.compose.ui.platform.LocalDensity
import androidx.compose.ui.res.painterResource
import androidx.compose.ui.res.stringResource
import androidx.compose.ui.text.AnnotatedString
import androidx.compose.ui.text.SpanStyle
import androidx.compose.ui.text.buildAnnotatedString
import androidx.compose.ui.text.font.FontFamily
import androidx.compose.ui.text.font.FontStyle
import androidx.compose.ui.text.font.FontWeight
import androidx.compose.ui.text.style.TextDecoration
import androidx.compose.ui.unit.IntSize
import androidx.compose.ui.unit.dp
import com.pico.spatial.ui.design.Button
import com.pico.spatial.ui.design.ButtonDefaults
import com.pico.spatial.ui.design.Icon
import com.pico.spatial.ui.design.PicoTheme
import com.pico.spatial.ui.design.Text
import com.pico.spatial.ui.design.TextField
import com.pico.spatial.ui.design.TitleBar
import kotlinx.coroutines.delay
import kotlinx.coroutines.flow.Flow
import kotlinx.coroutines.flow.MutableStateFlow
import kotlinx.coroutines.flow.StateFlow
import persona.core.contracts.AgentState
import persona.core.contracts.Interaction
import persona.core.contracts.Machine
import persona.core.contracts.SessionKey
import persona.core.domain.sort.canSend
import persona.core.contracts.SessionReviewRequest
import persona.core.contracts.api.TerminalSize
import persona.core.contracts.api.isPaneAddress
import persona.core.domain.answer.AnswerAction
import persona.core.domain.answer.AnswerDraft
import persona.core.domain.tasks.SessionReviewPresentation
import persona.spacepro.R
import persona.spacepro.state.ScrollTailFingerprint
import persona.spacepro.state.SpatialFollowBottomPolicy
import persona.spacepro.state.SpatialTerminalControlState
import persona.spacepro.state.SpatialTerminalFormatter
import persona.spacepro.state.SpatialUiState
import persona.spacepro.state.TerminalStyledLine
import persona.spacepro.state.SubwindowMode
import persona.spacepro.state.SubwindowTab
import persona.spacepro.state.TerminalGeometry
import persona.spacepro.state.TerminalKeyMapper
import persona.spacepro.state.TerminalPanelRole
import persona.spacepro.state.VoiceMeterFrame
import persona.spacepro.state.WorkspaceMode

private val SilentSubwindowMeter: StateFlow<VoiceMeterFrame> = MutableStateFlow(VoiceMeterFrame.Silent)

/**
 * Attached right-hand companion `Subwindow` content (native `Material.Regular` glass — do not double-wrap glass per CE-001).
 * Enforces >= 60 dp hit targets, >= 16 dp gaps, >= 24 dp separation between Approve and Deny,
 * and crisp 6DoF tactile confirmation on explicit approval/answer submission.
 */
@Composable
fun CompanionSubwindowContent(
    state: SpatialUiState,
    voiceMeterFlow: StateFlow<VoiceMeterFrame> = SilentSubwindowMeter,
    mode: SubwindowMode,
    onClose: () -> Unit,
    onSwitchTab: (SubwindowTab) -> Unit,
    onPopOutAgent: (SessionKey) -> Unit,
    onOpenRemoteScreen: ((Machine) -> Unit)? = null,
    onInterruptSession: (SessionKey) -> Unit,
    onSendTerminalKeys: (SessionKey, List<String>, String) -> Boolean,
    onTerminalViewport: (SessionKey, TerminalPanelRole, TerminalSize) -> Unit = { _, _, _ -> },
    onTerminalPanelGone: (SessionKey, TerminalPanelRole) -> Unit = { _, _ -> },
    onTakeOverTerminal: ((SessionKey) -> Unit)? = null,
    onStartDictation: (SessionKey, View?) -> Long = { _, _ -> 0L },
    onStopDictation: (sendNow: Boolean, captureToken: Long?) -> Unit = { _, _ -> },
    onCancelDictation: (captureToken: Long?) -> Unit = {},
    onUpdateDraft: (SessionKey, String) -> Unit,
    onSendMessage: (SessionKey, String, Set<String>?, Long?) -> Unit,
    onSendQuickPrompt: (SessionKey, String) -> Unit = { key, prompt -> onSendMessage(key, prompt, null, null) },
    onToggleToolGroup: (String) -> Unit,
    photoActions: PhotoComposerActions? = null,
    starredActions: StarredMessageActions? = null,
    onClearHighlightedMessage: (() -> Unit)? = null,
    onMarkPlanRead: (String) -> Unit,
    onResolveInteraction: (Interaction, AnswerAction, AnswerDraft) -> Unit,
    onRetryItems: ((SessionKey) -> Unit)? = null,
    transcriptPagingActions: TranscriptPagingActions? = null,
    onLoadChatImage: (suspend (SessionKey, String) -> ByteArray?)? = null,
    onToggleSessionReviewPicker: ((SessionKey) -> Unit)? = null,
    onRefreshSessionReview: ((SessionKey) -> Unit)? = null,
    onStartSessionReview: ((SessionKey, SessionReviewRequest) -> Unit)? = null,
    onCloseSessionReviewPicker: ((SessionKey) -> Unit)? = null,
    sessionFilesActions: SessionFilesActions? = null,
    agentLifecycleActions: AgentLifecycleActions? = null,
    agentModeActions: AgentModeActions? = null,
    terminalPaneCallbacks: TerminalPaneCallbacks? = null,
    swarmBoardActions: SwarmBoardActions? = null,
) {
    val palette = LocalSpatialPalette.current
    Column(
        modifier = Modifier
            .fillMaxSize()
            .clip(RoundedCornerShape(SpatialTokens.CardRadius))
            .background(palette.canvasSurface),
        verticalArrangement = Arrangement.spacedBy(SpatialTokens.GapMin),
    ) {
        if (mode == SubwindowMode.None || mode == SubwindowMode.PicoHooks) return
        val inspectedKey = (mode as? SubwindowMode.AgentInspector)?.sessionKey
        val inspectedSession = inspectedKey?.let { key ->
            state.sessionByKey[key]?.let(state.agentLifecycle::effectiveSession)
        }
        var lifecycleTrayOpen by remember(inspectedKey) { mutableStateOf(false) }
        var modesTrayOpen by remember(inspectedKey) { mutableStateOf(false) }
        val headerTitle = when (mode) {
            is SubwindowMode.AgentInspector ->
                inspectedSession?.displayTitle ?: stringResource(R.string.spacepro_computer_sessions)
            is SubwindowMode.TerminalPane -> {
                val machineName = state.machineById[mode.paneKey.machineId]?.displayName
                val paneTitle = if (mode.isHomeSpace && mode.title.isBlank()) {
                    stringResource(R.string.spacepro_terminals_home_shell)
                } else {
                    mode.title.ifBlank { mode.paneId }
                }
                if (!machineName.isNullOrBlank()) "$machineName · $paneTitle" else paneTitle
            }
            is SubwindowMode.NeedsYouReviewer -> stringResource(R.string.spacepro_pending_requests_title)
            SubwindowMode.None, SubwindowMode.PicoHooks -> ""
        }
        val usesBackIcon = mode is SubwindowMode.AgentInspector || mode is SubwindowMode.TerminalPane
        TitleBar(
            title = { Text(text = headerTitle, style = spatialSubtitleStyle(), maxLines = 1) },
            leadingActions = {
                SpatialSecondaryIconButton(onClick = onClose, modifier = Modifier.spatialIconTarget()) {
                    Icon(
                        painter = painterResource(if (usesBackIcon) R.drawable.ic_spacepro_back else R.drawable.ic_spacepro_close),
                        contentDescription = stringResource(if (usesBackIcon) R.string.spacepro_web_back else R.string.spacepro_close),
                        modifier = Modifier.size(22.dp),
                    )
                }
            },
            trailingActions = if (mode is SubwindowMode.AgentInspector) {
                {
                    Row(horizontalArrangement = Arrangement.spacedBy(SpatialTokens.GapMin)) {
                        if (agentModeActions != null) {
                            SpatialAgentModesHeaderAction(
                                session = inspectedSession,
                                state = state,
                                expanded = modesTrayOpen,
                                onToggleExpanded = {
                                    modesTrayOpen = !modesTrayOpen
                                    if (modesTrayOpen) lifecycleTrayOpen = false
                                },
                            )
                        }
                        if (agentLifecycleActions != null) {
                            SpatialAgentLifecycleHeaderAction(
                                session = inspectedSession,
                                expanded = lifecycleTrayOpen,
                                onToggleExpanded = {
                                    lifecycleTrayOpen = !lifecycleTrayOpen
                                    if (lifecycleTrayOpen) modesTrayOpen = false
                                },
                            )
                        }
                        if (onToggleSessionReviewPicker != null) {
                            SpatialSessionReviewHeaderAction(
                                toolbar = AgentToolbar.Inspector,
                                state = state,
                                session = inspectedSession,
                                onTogglePicker = { onToggleSessionReviewPicker(mode.sessionKey) },
                            )
                        }
                        if (inspectedSession?.foldedState == AgentState.Working) {
                            SpatialSecondaryIconButton(
                                onClick = { onInterruptSession(mode.sessionKey) },
                                modifier = Modifier.spatialIconTarget(),
                            ) {
                                Icon(
                                    painter = painterResource(R.drawable.ic_spacepro_stop),
                                    contentDescription = stringResource(R.string.spacepro_interrupt),
                                    tint = palette.dangerAccent,
                                    modifier = Modifier.size(20.dp),
                                )
                            }
                        }
                        val inspectedMachine = inspectedSession?.let { s ->
                            state.machineById[s.machineId]?.takeIf { it.online && AgentToolbar.Inspector.remoteScreen }
                        }
                        if (inspectedMachine != null && onOpenRemoteScreen != null) {
                            SpatialSecondaryIconButton(
                                onClick = { onOpenRemoteScreen(inspectedMachine) },
                                modifier = Modifier.spatialIconTarget(),
                            ) {
                                Icon(
                                    painter = painterResource(R.drawable.ic_spacepro_screen),
                                    contentDescription = stringResource(R.string.spacepro_open_remote_screen),
                                    modifier = Modifier.size(20.dp),
                                )
                            }
                        }
                        if (AgentToolbar.Inspector.popOut) SpatialSecondaryIconButton(onClick = { onPopOutAgent(mode.sessionKey) }, modifier = Modifier.spatialIconTarget()) {
                            Icon(
                                painter = painterResource(R.drawable.ic_spacepro_popout),
                                contentDescription = stringResource(R.string.spacepro_popout_window),
                                modifier = Modifier.size(22.dp),
                            )
                        }
                    }
                }
            } else null,
        )
        if (mode is SubwindowMode.AgentInspector && agentModeActions != null) {
            SpatialAgentModesTray(
                expanded = modesTrayOpen,
                state = state,
                session = inspectedSession,
                actions = agentModeActions,
            )
        }
        when (mode) {
            is SubwindowMode.AgentInspector -> AgentInspectorSubwindow(
                state = state,
                voiceMeterFlow = voiceMeterFlow,
                mode = mode,
                onSwitchTab = onSwitchTab,
                onSendTerminalKeys = onSendTerminalKeys,
                onTerminalViewport = onTerminalViewport,
                onTerminalPanelGone = onTerminalPanelGone,
                onTakeOverTerminal = onTakeOverTerminal ?: terminalPaneCallbacks?.onTakeOverTerminal,
                onStartDictation = onStartDictation,
                onStopDictation = onStopDictation,
                onCancelDictation = onCancelDictation,
                onUpdateDraft = onUpdateDraft,
                onSendMessage = onSendMessage,
                onSendQuickPrompt = onSendQuickPrompt,
                onToggleToolGroup = onToggleToolGroup,
                photoActions = photoActions,
                starredActions = starredActions,
                onClearHighlightedMessage = onClearHighlightedMessage,
                onMarkPlanRead = onMarkPlanRead,
                onResolveInteraction = onResolveInteraction,
                onRetryItems = onRetryItems,
                transcriptPagingActions = transcriptPagingActions,
                onLoadChatImage = onLoadChatImage,
                onRefreshSessionReview = onRefreshSessionReview,
                onStartSessionReview = onStartSessionReview,
                onCloseSessionReviewPicker = onCloseSessionReviewPicker,
                sessionFilesActions = sessionFilesActions,
                agentLifecycleActions = agentLifecycleActions,
                lifecycleTrayOpen = lifecycleTrayOpen,
                swarmBoardActions = swarmBoardActions,
            )
            is SubwindowMode.TerminalPane -> {
                if (terminalPaneCallbacks != null) {
                    SpatialStandaloneTerminalToolbar(
                        mode = mode,
                        state = state,
                        callbacks = terminalPaneCallbacks,
                    )
                }
                Box(modifier = Modifier.weight(1f).fillMaxWidth()) {
                    LiveTerminalPanel(
                        sessionKey = mode.paneKey,
                        role = TerminalPanelRole.Inspector,
                        state = state,
                        onSendTerminalKeys = onSendTerminalKeys,
                        onTerminalViewport = onTerminalViewport,
                        onTerminalPanelGone = onTerminalPanelGone,
                        onTakeOverTerminal = onTakeOverTerminal ?: terminalPaneCallbacks?.onTakeOverTerminal,
                    )
                }
            }
            is SubwindowMode.NeedsYouReviewer -> NeedsYouSubwindow(
                state = state,
                focusedId = mode.interactionId,
                onMarkPlanRead = onMarkPlanRead,
                onResolveInteraction = onResolveInteraction,
                onSendQuickPrompt = onSendQuickPrompt,
            )
            SubwindowMode.None, SubwindowMode.PicoHooks -> Unit
        }
    }
}

@Composable
private fun ColumnScope.AgentInspectorSubwindow(
    state: SpatialUiState,
    voiceMeterFlow: StateFlow<VoiceMeterFrame>,
    mode: SubwindowMode.AgentInspector,
    onSwitchTab: (SubwindowTab) -> Unit,
    onSendTerminalKeys: (SessionKey, List<String>, String) -> Boolean,
    onTerminalViewport: (SessionKey, TerminalPanelRole, TerminalSize) -> Unit = { _, _, _ -> },
    onTerminalPanelGone: (SessionKey, TerminalPanelRole) -> Unit = { _, _ -> },
    onTakeOverTerminal: ((SessionKey) -> Unit)? = null,
    onStartDictation: (SessionKey, View?) -> Long = { _, _ -> 0L },
    onStopDictation: (sendNow: Boolean, captureToken: Long?) -> Unit = { _, _ -> },
    onCancelDictation: (captureToken: Long?) -> Unit = {},
    onUpdateDraft: (SessionKey, String) -> Unit,
    onSendMessage: (SessionKey, String, Set<String>?, Long?) -> Unit,
    onSendQuickPrompt: (SessionKey, String) -> Unit,
    onToggleToolGroup: (String) -> Unit,
    photoActions: PhotoComposerActions?,
    starredActions: StarredMessageActions? = null,
    onClearHighlightedMessage: (() -> Unit)? = null,
    onMarkPlanRead: (String) -> Unit,
    onResolveInteraction: (Interaction, AnswerAction, AnswerDraft) -> Unit,
    onRetryItems: ((SessionKey) -> Unit)? = null,
    transcriptPagingActions: TranscriptPagingActions? = null,
    onLoadChatImage: (suspend (SessionKey, String) -> ByteArray?)? = null,
    onRefreshSessionReview: ((SessionKey) -> Unit)? = null,
    onStartSessionReview: ((SessionKey, SessionReviewRequest) -> Unit)? = null,
    onCloseSessionReviewPicker: ((SessionKey) -> Unit)? = null,
    sessionFilesActions: SessionFilesActions? = null,
    agentLifecycleActions: AgentLifecycleActions? = null,
    lifecycleTrayOpen: Boolean = false,
    swarmBoardActions: SwarmBoardActions? = null,
) {
    val palette = LocalSpatialPalette.current
    val session = state.sessionByKey[mode.sessionKey]?.let(state.agentLifecycle::effectiveSession)

    if (agentLifecycleActions != null) {
        SpatialAgentLifecycleTray(
            expanded = lifecycleTrayOpen,
            state = state,
            session = session,
            actions = agentLifecycleActions,
        )
    }

    if (onRefreshSessionReview != null && onStartSessionReview != null && onCloseSessionReviewPicker != null) {
        SpatialSessionReviewPickerBar(
            state = state,
            session = session,
            onRefresh = { onRefreshSessionReview(mode.sessionKey) },
            onStartReview = { request -> onStartSessionReview(mode.sessionKey, request) },
            onClose = { onCloseSessionReviewPicker(mode.sessionKey) },
        )
    }

    Row(
        modifier = Modifier.fillMaxWidth().padding(horizontal = 20.dp),
        horizontalArrangement = Arrangement.spacedBy(SpatialTokens.GapCozy),
    ) {
        Row(
            modifier = Modifier
                .adaptiveGlassSurface(fill = palette.controlFill, rim = palette.rimLight, radius = SpatialTokens.PillRadius)
                .padding(3.dp),
        ) {
            SpatialSegment(stringResource(R.string.spacepro_subwindow_chat_tab), mode.tab == SubwindowTab.Chat) {
                onSwitchTab(SubwindowTab.Chat)
            }
            SpatialSegment(stringResource(R.string.spacepro_subwindow_terminal_tab), mode.tab == SubwindowTab.Terminal) {
                onSwitchTab(SubwindowTab.Terminal)
            }
            SpatialSegment(stringResource(R.string.spacepro_subwindow_approvals_tab), mode.tab == SubwindowTab.Approvals) {
                onSwitchTab(SubwindowTab.Approvals)
            }
            SpatialSegment(stringResource(R.string.spacepro_subwindow_changes_tab), mode.tab == SubwindowTab.Changes) {
                onSwitchTab(SubwindowTab.Changes)
            }
        }
    }

    Spacer(modifier = Modifier.height(4.dp))
    Box(modifier = Modifier.weight(1f).fillMaxWidth()) {
        Crossfade(
            targetState = mode.tab,
            animationSpec = tween(durationMillis = 180),
            label = "subwindow_tab_crossfade",
        ) { activeTab ->
            when (activeTab) {
                SubwindowTab.Terminal -> LiveTerminalPanel(
                    sessionKey = mode.sessionKey,
                    role = TerminalPanelRole.Inspector,
                    state = state,
                    onSendTerminalKeys = onSendTerminalKeys,
                    onTerminalViewport = onTerminalViewport,
                    onTerminalPanelGone = onTerminalPanelGone,
                    onTakeOverTerminal = onTakeOverTerminal,
                )
                SubwindowTab.Chat -> if (session != null) {
                    ConversationPane(
                        session = session,
                        state = state,
                        voiceMeterFlow = voiceMeterFlow,
                        composerPlaceholder = stringResource(R.string.spacepro_agent_composer_placeholder),
                        onStartDictation = { view -> onStartDictation(session.key, view) },
                        onStopDictation = onStopDictation,
                        onCancelDictation = onCancelDictation,
                        onUpdateDraft = onUpdateDraft,
                        onSendMessage = onSendMessage,
                        onSendQuickPrompt = onSendQuickPrompt,
                        onToggleToolGroup = onToggleToolGroup,
                        onRetryItems = onRetryItems,
                        transcriptPagingActions = transcriptPagingActions,
                        onLoadChatImage = onLoadChatImage,
                        photoActions = photoActions,
                        starredActions = starredActions,
                        swarmBoardActions = swarmBoardActions,
                        onClearHighlightedMessage = onClearHighlightedMessage,
                    )
                } else {
                    Text(
                        text = stringResource(R.string.spacepro_session_unavailable),
                        style = spatialBodyStyle(),
                        modifier = Modifier.padding(SpatialTokens.GapRelaxed),
                    )
                }
                SubwindowTab.Approvals -> {
                    val sessionCards = if (persona.spacepro.state.SpatialSwarmBoardModel.isReadOnlySwarmStub(session)) {
                        emptyList()
                    } else {
                        state.actionableBySession[mode.sessionKey].orEmpty()
                    }
                    PendingApprovalList(
                        interactions = sessionCards,
                        reviewedPlanIds = state.reviewedPlanIds,
                        resolvingInteractionIds = state.resolvingInteractionIds,
                        interactionAckResetGenerations = state.interactionAckResetGenerations,
                        onMarkPlanRead = onMarkPlanRead,
                        onResolve = onResolveInteraction,
                        onQuickReply = onSendQuickPrompt,
                    )
                }
                SubwindowTab.Changes -> {
                    val inspectorSpeaker = session?.let { active ->
                        if (active.assistant) stringResource(R.string.spacepro_app_name)
                        else active.agentLabel.takeIf(String::isNotBlank) ?: active.displayTitle
                    }.orEmpty()
                    val inspectorOptimistic = state.optimisticMessages[mode.sessionKey].orEmpty()
                    SpatialSessionFilesPane(
                        sessionKey = mode.sessionKey,
                        filesState = state.sessionFilesBySession[mode.sessionKey],
                        actions = sessionFilesActions,
                        hubGeneration = state.machineTelemetry.hubGeneration,
                        session = session,
                        transcriptTitle = session?.displayTitle.orEmpty(),
                        transcriptSpeaker = inspectorSpeaker,
                        transcriptComputerName = state.machines.firstOrNull { it.id == mode.sessionKey.machineId }?.displayName,
                        transcriptCanSend = session?.canSend == true,
                        transcriptItems = state.itemsBySession[mode.sessionKey].orEmpty(),
                        transcriptItemsLoad = state.itemsLoadBySession[mode.sessionKey],
                        transcriptLocalSending = inspectorOptimistic.any {
                            it.status == persona.spacepro.state.OptimisticStatus.Processing
                        },
                        transcriptLocalQueued = inspectorOptimistic.any {
                            it.status == persona.spacepro.state.OptimisticStatus.Held
                        },
                        transcriptMutationState = state.transcriptMutationsBySession[mode.sessionKey],
                    )
                }
            }
        }
    }
}

private val TerminalPanelPadding = 16.dp
private val TerminalLineSpacing = 6.dp
private const val TerminalResizeDebounceMs = 150L

@Composable
fun LiveTerminalPanel(
    sessionKey: SessionKey,
    role: TerminalPanelRole,
    state: SpatialUiState,
    onSendTerminalKeys: (SessionKey, List<String>, String) -> Boolean,
    onTerminalViewport: (SessionKey, TerminalPanelRole, TerminalSize) -> Unit = { _, _, _ -> },
    onTerminalPanelGone: (SessionKey, TerminalPanelRole) -> Unit = { _, _ -> },
    onTakeOverTerminal: ((SessionKey) -> Unit)? = null,
    terminalSnapshotFlow: Flow<persona.spacepro.state.TerminalSnapshot?>? = null,
    initialTerminalSnapshot: persona.spacepro.state.TerminalSnapshot? = null,
) {
    val palette = LocalSpatialPalette.current
    val context = LocalContext.current
    val confirmHaptic = rememberSpatialConfirmHaptic()
    val playSound = rememberSpatialAudioFeedback()
    val metaStyle = spatialMetaStyle()
    val monoStyle = remember(metaStyle) { metaStyle.copy(fontFamily = FontFamily.Monospace) }
    val snapshot = if (terminalSnapshotFlow != null) {
        terminalSnapshotFlow.collectAsState(initial = initialTerminalSnapshot ?: state.terminalSnapshots[sessionKey]).value
    } else {
        state.terminalSnapshots[sessionKey]
    }
    val sessionRow = state.sessionByKey[sessionKey]
    val controlState = snapshot?.controlState ?: SpatialTerminalControlState.Unknown
    val canType = !persona.spacepro.state.SpatialSwarmBoardModel.isReadOnlySwarmStub(sessionRow) &&
        when {
            state.workspaceMode == WorkspaceMode.Demo -> true
            sessionKey.isPaneAddress -> snapshot?.isLive == true && controlState == SpatialTerminalControlState.Active
            else -> snapshot?.isLive == true &&
                controlState != SpatialTerminalControlState.Busy &&
                controlState != SpatialTerminalControlState.TakenOver
        }
    var cmdInput by remember(sessionKey) { mutableStateOf("") }
    var copied by remember(sessionKey) { mutableStateOf(false) }
    val density = LocalDensity.current
    val typographyScale = LocalSpatialTypographyScale.current
    val terminalFontSp = SpatialTypographyMetrics.metaFontSp(typographyScale)
    val focusRequester = remember(sessionKey) { FocusRequester() }
    var containerSizePx by remember(sessionKey) { mutableStateOf(IntSize.Zero) }
    val fitted = remember(containerSizePx, terminalFontSp, density.density, density.fontScale) {
        if (containerSizePx.width <= 0 || containerSizePx.height <= 0) {
            null
        } else {
            val inner = TerminalPanelPadding.value * 2
            val cell = TerminalGeometry.estimateCell(
                fontSp = terminalFontSp,
                lineSpacingDp = TerminalLineSpacing.value,
                fontScale = density.fontScale,
            )
            TerminalGeometry.fit(
                widthDp = containerSizePx.width / density.density - inner,
                heightDp = containerSizePx.height / density.density - inner,
                cell = cell,
            )
        }
    }
    val listState = rememberLazyListState()
    val styledLines = remember(snapshot) {
        snapshot?.styledLines?.takeIf { it.isNotEmpty() }
            ?: snapshot?.lines.orEmpty().map { TerminalStyledLine(it) }
    }
    val firstLineSeq = snapshot?.droppedScrollbackCount ?: 0
    val pinnedToBottom by remember(listState, styledLines.size) {
        derivedStateOf {
            val layout = listState.layoutInfo
            val lastVisible = layout.visibleItemsInfo.lastOrNull()
            SpatialFollowBottomPolicy.isNearBottom(
                totalCount = styledLines.size,
                lastVisibleIndex = lastVisible?.index,
                lastVisibleBottomPx = lastVisible?.let { it.offset + it.size },
                viewportEndPx = layout.viewportEndOffset,
            )
        }
    }
    var previousTail by remember { mutableStateOf<ScrollTailFingerprint?>(null) }
    val currentTail = remember(sessionKey, styledLines) {
        val lastLine = styledLines.lastOrNull()?.text.orEmpty()
        ScrollTailFingerprint(
            sessionKey = sessionKey,
            itemCount = styledLines.size,
            tailLength = lastLine.length,
            tailId = "${styledLines.size}:${snapshot?.cursorRow ?: -1}:${snapshot?.cursorCol ?: -1}:$lastLine",
        )
    }

    LaunchedEffect(copied) {
        if (copied) {
            delay(1_600)
            copied = false
        }
    }
    LaunchedEffect(currentTail) {
        if (SpatialFollowBottomPolicy.shouldAutoScroll(pinnedToBottom, previousTail, currentTail)) {
            listState.scrollToItem((styledLines.size - 1).coerceAtLeast(0))
        }
        previousTail = currentTail
    }
    LaunchedEffect(sessionKey, fitted, snapshot?.cols, snapshot?.rows) {
        val size = fitted ?: return@LaunchedEffect
        delay(TerminalResizeDebounceMs)
        onTerminalViewport(sessionKey, role, size)
    }
    DisposableEffect(sessionKey, role) {
        onDispose { onTerminalPanelGone(sessionKey, role) }
    }

    Column(
        modifier = Modifier
            .fillMaxSize()
            .padding(start = 20.dp, end = 20.dp, bottom = 20.dp),
        verticalArrangement = Arrangement.spacedBy(SpatialTokens.GapMin),
    ) {
        val statusColor = when {
            state.workspaceMode == WorkspaceMode.Demo -> palette.accent
            controlState == SpatialTerminalControlState.Busy ||
                controlState == SpatialTerminalControlState.TakenOver ||
                controlState == SpatialTerminalControlState.Unsupported -> palette.cautionText
            canType -> palette.unreadDot
            else -> palette.accent
        }
        val copyText = {
            val text = SpatialTerminalFormatter.copyableText(snapshot)
            if (text.isNotEmpty()) {
                val clipboard = context.getSystemService(Context.CLIPBOARD_SERVICE) as? ClipboardManager
                clipboard?.setPrimaryClip(ClipData.newPlainText("terminal", text))
                confirmHaptic()
                playSound(SpatialSoundCue.Success)
                copied = true
            }
        }
        Row(
            modifier = Modifier.fillMaxWidth(),
            verticalAlignment = Alignment.CenterVertically,
            horizontalArrangement = Arrangement.spacedBy(8.dp),
        ) {
            StatusDot(color = statusColor, size = 8.dp)
            Text(
                text = stringResource(
                    when {
                        state.workspaceMode == WorkspaceMode.Demo -> R.string.spacepro_terminal_demo
                        controlState == SpatialTerminalControlState.Busy -> R.string.spacepro_terminal_control_busy
                        controlState == SpatialTerminalControlState.TakenOver -> R.string.spacepro_terminal_control_taken
                        controlState == SpatialTerminalControlState.Unsupported -> R.string.spacepro_terminal_control_unsupported
                        sessionKey.isPaneAddress && controlState == SpatialTerminalControlState.Starting ->
                            R.string.spacepro_terminal_control_starting
                        snapshot?.isLive == true -> R.string.spacepro_terminal_live
                        else -> R.string.spacepro_terminal_disconnected
                    },
                ),
                style = metaStyle,
                color = statusColor,
            )
            Text(
                text = "· " + stringResource(
                    R.string.spacepro_terminal_size_hint,
                    snapshot?.cols ?: TerminalGeometry.DEFAULT_COLS,
                    snapshot?.rows ?: TerminalGeometry.DEFAULT_ROWS,
                ),
                style = metaStyle,
                color = PicoTheme.colorScheme.labelSecondary,
                maxLines = 1,
                modifier = Modifier.weight(1f),
            )
            SpatialTerminalControlTakeOverAction(
                sessionKey = sessionKey,
                controlState = controlState,
                onTakeOverTerminal = onTakeOverTerminal,
            )
            if (styledLines.isNotEmpty()) {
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
                        style = metaStyle,
                        maxLines = 1,
                    )
                }
            }
        }

        LazyColumn(
            state = listState,
            modifier = Modifier
                .weight(1f)
                .fillMaxWidth()
                .readingSurface(fill = palette.terminalSurface)
                .spatialControlFocus()
                .onSizeChanged { px ->
                    containerSizePx = px
                }
                .focusRequester(focusRequester)
                .onPreviewKeyEvent { event ->
                    if (!canType || event.type != KeyEventType.KeyDown) return@onPreviewKeyEvent false
                    val native = event.nativeKeyEvent
                    val plainMeta = native.metaState and
                        android.view.KeyEvent.META_CTRL_MASK.inv() and
                        android.view.KeyEvent.META_ALT_MASK.inv()
                    if (TerminalKeyMapper.isModifierOnly(native.keyCode)) return@onPreviewKeyEvent true
                    when (
                        val input = TerminalKeyMapper.map(
                            keyCode = native.keyCode,
                            unicodeChar = native.getUnicodeChar(plainMeta),
                            ctrl = native.isCtrlPressed,
                            alt = native.isAltPressed,
                            shift = native.isShiftPressed,
                        )
                    ) {
                        is TerminalKeyMapper.Input.Named -> {
                            onSendTerminalKeys(sessionKey, listOf(input.name), "")
                        }
                        is TerminalKeyMapper.Input.Text -> {
                            onSendTerminalKeys(sessionKey, emptyList(), input.text)
                        }
                        null -> false
                    }
                }
                .focusable(enabled = canType)
                .clickable(
                    enabled = canType,
                    onClickLabel = stringResource(R.string.spacepro_terminal_keyboard_hint),
                ) { focusRequester.requestFocus() }
                .padding(TerminalPanelPadding),
            verticalArrangement = Arrangement.spacedBy(TerminalLineSpacing),
        ) {
            items(count = styledLines.size, key = { idx -> firstLineSeq + idx }) { idx ->
                val line = styledLines[idx]
                if (line.spans.isEmpty()) {
                    Text(
                        text = line.text,
                        style = monoStyle,
                        color = if (line.text.startsWith("$")) palette.terminalPrompt else palette.terminalText,
                    )
                } else {
                    val annotated = remember(line, palette.isDark) { buildTerminalAnnotatedLine(line, palette) }
                    Text(
                        text = annotated,
                        style = monoStyle,
                        color = palette.terminalText,
                    )
                }
            }
        }

        val keyColors = ButtonDefaults.buttonColors(
            containerColor = palette.controlFill,
            contentColor = palette.primaryInk,
        )
        Row(horizontalArrangement = Arrangement.spacedBy(SpatialTokens.GapCozy)) {
            Button(
                onClick = { val _ = onSendTerminalKeys(sessionKey, listOf("enter"), "") },
                enabled = canType,
                size = ButtonDefaults.Regular,
                modifier = Modifier.spatialCompactHitTarget(),
                colors = keyColors,
            ) { Text(text = stringResource(R.string.spacepro_key_enter), style = metaStyle, maxLines = 1) }
            Button(
                onClick = { val _ = onSendTerminalKeys(sessionKey, listOf("tab"), "") },
                enabled = canType,
                size = ButtonDefaults.Regular,
                modifier = Modifier.spatialCompactHitTarget(),
                colors = keyColors,
            ) { Text(text = stringResource(R.string.spacepro_key_tab), style = metaStyle, maxLines = 1) }
            Button(
                onClick = { val _ = onSendTerminalKeys(sessionKey, listOf("esc"), "") },
                enabled = canType,
                size = ButtonDefaults.Regular,
                modifier = Modifier.spatialCompactHitTarget(),
                colors = keyColors,
            ) { Text(text = stringResource(R.string.spacepro_key_esc), style = metaStyle, maxLines = 1) }
            Button(
                onClick = { val _ = onSendTerminalKeys(sessionKey, listOf("ctrl+c"), "") },
                enabled = canType,
                size = ButtonDefaults.Regular,
                modifier = Modifier.spatialCompactHitTarget(),
                colors = keyColors,
            ) { Text(text = stringResource(R.string.spacepro_key_ctrl_c), style = metaStyle, maxLines = 1) }
        }

        Row(
            modifier = Modifier.fillMaxWidth(),
            verticalAlignment = Alignment.CenterVertically,
            horizontalArrangement = Arrangement.spacedBy(SpatialTokens.GapCozy),
        ) {
            TextField(
                value = cmdInput,
                enabled = canType,
                onValueChange = { cmdInput = it },
                modifier = Modifier.weight(1f).defaultMinSize(minHeight = SpatialTokens.HitMin),
                placeholder = { Text(text = stringResource(R.string.spacepro_terminal_send_hint), style = metaStyle) },
                singleLine = true,
            )
            Button(
                onClick = {
                    val trimmed = cmdInput.trim()
                    if (trimmed.isNotEmpty() && onSendTerminalKeys(sessionKey, listOf("enter"), trimmed)) {
                        cmdInput = ""
                    }
                },
                enabled = canType && cmdInput.isNotBlank(),
                size = ButtonDefaults.Regular,
                modifier = Modifier.spatialHitTarget(),
                colors = ButtonDefaults.buttonColors(
                    containerColor = PicoTheme.colorScheme.fillPrimary,
                    contentColor = PicoTheme.colorScheme.labelPrimaryLight,
                ),
            ) {
                Text(text = stringResource(R.string.spacepro_send), style = spatialBodyStyle(), maxLines = 1)
            }
        }
    }
}

@Composable
private fun NeedsYouSubwindow(
    state: SpatialUiState,
    focusedId: String?,
    onMarkPlanRead: (String) -> Unit,
    onResolveInteraction: (Interaction, AnswerAction, AnswerDraft) -> Unit,
    onSendQuickPrompt: (SessionKey, String) -> Unit,
) {
    val ordered = remember(state.actionableInteractions, focusedId) {
        if (focusedId == null) state.actionableInteractions
        else state.actionableInteractions.sortedByDescending { it.id == focusedId }
    }
    PendingApprovalList(
        interactions = ordered,
        reviewedPlanIds = state.reviewedPlanIds,
        resolvingInteractionIds = state.resolvingInteractionIds,
        interactionAckResetGenerations = state.interactionAckResetGenerations,
        onMarkPlanRead = onMarkPlanRead,
        onResolve = onResolveInteraction,
        onQuickReply = onSendQuickPrompt,
    )
}

@Composable
fun PendingApprovalList(
    interactions: List<Interaction>,
    reviewedPlanIds: Set<String>,
    onMarkPlanRead: (String) -> Unit,
    onResolve: (Interaction, AnswerAction, AnswerDraft) -> Unit,
    onQuickReply: ((SessionKey, String) -> Unit)? = null,
    resolvingInteractionIds: Set<String> = emptySet(),
    interactionAckResetGenerations: Map<String, Int> = emptyMap(),
) {
    val confirmHaptic = rememberSpatialConfirmHaptic()
    if (interactions.isEmpty()) {
        Box(modifier = Modifier.fillMaxSize().padding(24.dp), contentAlignment = Alignment.Center) {
            Text(
                text = stringResource(R.string.spacepro_no_pending_requests),
                style = spatialBodyStyle(),
                color = PicoTheme.colorScheme.labelSecondary,
            )
        }
        return
    }
    LazyColumn(
        modifier = Modifier.fillMaxSize().padding(start = 20.dp, end = 20.dp, bottom = 20.dp),
        verticalArrangement = Arrangement.spacedBy(SpatialTokens.GapMin),
    ) {
        itemsIndexed(
            interactions,
            key = { _, it -> "${it.machineId}\u0000${it.sessionId}\u0000${it.id}\u0000${it.createdAt}" },
        ) { index, interaction ->
            ApprovalCard(
                interaction = interaction,
                planReviewed = interaction.id in reviewedPlanIds,
                resolvingInteractionIds = resolvingInteractionIds,
                ackResetGeneration = interactionAckResetGenerations[SessionReviewPresentation.occurrenceKey(interaction)] ?: 0,
                isPrimaryCard = index == 0,
                onMarkPlanRead = { onMarkPlanRead(interaction.id) },
                onResolve = { action, draft ->
                    if (action != AnswerAction.Deny && action != AnswerAction.Reject) {
                        confirmHaptic()
                    }
                    onResolve(interaction, action, draft)
                },
                onQuickReply = onQuickReply?.let { reply -> { text -> reply(interaction.sessionKey, text) } },
            )
        }
    }
}

@OptIn(ExperimentalLayoutApi::class)
@Composable
private fun ApprovalCard(
    interaction: Interaction,
    planReviewed: Boolean,
    isPrimaryCard: Boolean,
    onMarkPlanRead: () -> Unit,
    onResolve: (AnswerAction, AnswerDraft) -> Unit,
    onQuickReply: ((String) -> Unit)? = null,
    resolvingInteractionIds: Set<String> = emptySet(),
    ackResetGeneration: Int = 0,
) {
    val reviewModel = remember(interaction) { SessionReviewPresentation.cardOf(interaction) }
    if (reviewModel != null) {
        SpatialSessionReviewCard(
            interaction = interaction,
            model = reviewModel,
            busy = reviewModel.uid in resolvingInteractionIds,
            onResolve = onResolve,
        )
        return
    }
    val palette = LocalSpatialPalette.current

    Column(
        modifier = Modifier
            .fillMaxWidth()
            .readingSurface(fill = if (isPrimaryCard) palette.cautionContainer else palette.readingInset)
            .padding(18.dp),
        verticalArrangement = Arrangement.spacedBy(SpatialTokens.GapMin),
    ) {
        Row(
            modifier = Modifier.fillMaxWidth(),
            horizontalArrangement = Arrangement.SpaceBetween,
            verticalAlignment = Alignment.CenterVertically,
        ) {
            Text(
                text = interactionKindLabel(interaction.kind),
                style = spatialMetaStyle(),
                color = palette.cautionText,
            )
            interaction.sessionTitle?.takeIf(String::isNotBlank)?.let { title ->
                Text(
                    text = title,
                    style = spatialMetaStyle(),
                    color = PicoTheme.colorScheme.labelTertiary,
                    maxLines = 1,
                )
            }
        }

        val summaryText = interaction.summary
            ?: interaction.questions?.firstOrNull()?.question
            ?: interaction.dialog?.question
            ?: interaction.toolName.orEmpty()
        if (summaryText.isNotBlank()) {
            Text(
                text = summaryText,
                style = spatialBodyStyle(),
                color = PicoTheme.colorScheme.labelPrimary,
            )
        }

        val fullPlan = interaction.plan?.takeIf(String::isNotBlank)
        if (interaction.kind == "plan" && fullPlan != null) {
            // Render the complete scrollable plan with formatted Markdown before unlocking ApproveAll.
            Box(
                modifier = Modifier
                    .fillMaxWidth()
                    .heightIn(max = 260.dp)
                    .clip(RoundedCornerShape(SpatialTokens.ControlRadius))
                    .background(palette.terminalSurface)
                    .padding(14.dp)
                    .verticalScroll(rememberScrollState()),
            ) {
                SpatialMarkdownText(markdown = fullPlan)
            }
        }

        val secondaryColors = ButtonDefaults.buttonColors(
            containerColor = palette.controlFill,
            contentColor = palette.primaryInk,
        )
        if (onQuickReply != null && (interaction.kind == "permission" || interaction.kind == "plan")) {
            FlowRow(
                horizontalArrangement = Arrangement.spacedBy(SpatialTokens.GapCozy),
                verticalArrangement = Arrangement.spacedBy(SpatialTokens.GapCozy),
            ) {
                for (label in SpatialEntries.reviewPrompts) {
                    val text = stringResource(label)
                    Button(
                        onClick = { onQuickReply(text) },
                        size = ButtonDefaults.Regular,
                        modifier = Modifier.spatialCompactHitTarget(),
                        colors = secondaryColors,
                    ) {
                        Text(text = text, style = spatialMetaStyle(), maxLines = 1)
                    }
                }
            }
        }

        when (interaction.kind) {
            "permission" -> SpatialPermissionControls(
                interaction = interaction,
                isPrimaryCard = isPrimaryCard,
                ackResetGeneration = ackResetGeneration,
                onResolve = onResolve,
            )

            "plan" -> Column(verticalArrangement = Arrangement.spacedBy(SpatialTokens.GapMin)) {
                val hasPlanBody = !interaction.plan.isNullOrBlank()
                if (hasPlanBody && !planReviewed) {
                    Button(
                        onClick = onMarkPlanRead,
                        size = ButtonDefaults.Regular,
                        modifier = Modifier.fillMaxWidth().spatialHitTarget(),
                        colors = secondaryColors,
                    ) { Text(text = stringResource(R.string.spacepro_plan_mark_read), style = spatialBodyStyle(), maxLines = 1) }
                }
                Row(
                    modifier = Modifier.fillMaxWidth(),
                    verticalAlignment = Alignment.CenterVertically,
                ) {
                    Button(
                        onClick = { onResolve(AnswerAction.Reject, AnswerDraft()) },
                        size = ButtonDefaults.Regular,
                        modifier = Modifier.spatialHitTarget(),
                        colors = ButtonDefaults.buttonColors(
                            containerColor = palette.dangerContainer,
                            contentColor = palette.dangerAccent,
                        ),
                    ) { Text(text = stringResource(R.string.spacepro_deny), style = spatialBodyStyle(), maxLines = 1) }

                    Spacer(modifier = Modifier.width(SpatialTokens.DestructiveGap))
                    Spacer(modifier = Modifier.weight(1f))

                    Button(
                        onClick = { onResolve(AnswerAction.ApproveAll, AnswerDraft()) },
                        enabled = hasPlanBody && planReviewed,
                        size = ButtonDefaults.Regular,
                        modifier = Modifier.spatialHitTarget(),
                        colors = if (isPrimaryCard) {
                            ButtonDefaults.buttonColors(
                                containerColor = PicoTheme.colorScheme.fillPrimary,
                                contentColor = PicoTheme.colorScheme.labelPrimaryLight,
                            )
                        } else {
                            ButtonDefaults.buttonColors(
                                containerColor = palette.cautionContainer,
                                contentColor = palette.cautionText,
                            )
                        },
                    ) { Text(text = stringResource(R.string.spacepro_approve), style = spatialBodyStyle(), maxLines = 1) }
                }
            }

            "question" -> {
                val question = interaction.questions?.firstOrNull()
                if (question != null) {
                    Column(verticalArrangement = Arrangement.spacedBy(SpatialTokens.GapMin)) {
                        question.options.take(4).forEach { opt ->
                            Button(
                                onClick = {
                                    onResolve(
                                        AnswerAction.Submit,
                                        AnswerDraft(picks = mapOf(question.question to setOf(opt.label))),
                                    )
                                },
                                size = ButtonDefaults.Regular,
                                modifier = Modifier.spatialHitTarget(),
                            ) { Text(text = opt.label, style = spatialBodyStyle(), maxLines = 1) }
                        }
                    }
                }
            }

            "screen" -> {
                val dialog = interaction.dialog
                if (dialog != null) {
                    Column(verticalArrangement = Arrangement.spacedBy(SpatialTokens.GapMin)) {
                        dialog.options.take(4).forEach { opt ->
                            Button(
                                onClick = {
                                    onResolve(
                                        AnswerAction.ScreenOption,
                                        AnswerDraft(option = opt.key),
                                    )
                                },
                                size = ButtonDefaults.Regular,
                                modifier = Modifier.spatialHitTarget(),
                            ) { Text(text = opt.label, style = spatialBodyStyle(), maxLines = 1) }
                        }
                    }
                }
            }
        }
    }
}

private fun buildTerminalAnnotatedLine(
    line: TerminalStyledLine,
    palette: SpatialPalette,
): AnnotatedString = buildAnnotatedString {
    append(line.text)
    for (span in line.spans) {
        val start = span.start.coerceIn(0, line.text.length)
        val end = span.end.coerceIn(start, line.text.length)
        if (end <= start) continue
        val st = span.style
        val rawFg = SpatialTerminalFormatter.resolveColorArgb(st.fg, palette.isDark)?.let(::Color) ?: palette.terminalText
        val rawBg = SpatialTerminalFormatter.resolveColorArgb(st.bg, palette.isDark)?.let(::Color) ?: Color.Unspecified
        val (fg, bg) = when {
            span.isCursor -> palette.terminalSurface to palette.accent
            st.inverse -> (if (rawBg != Color.Unspecified) rawBg else palette.terminalSurface) to rawFg
            else -> rawFg to rawBg
        }
        val finalFg = if (st.dim && !span.isCursor) fg.copy(alpha = 0.65f) else fg
        val decorations = buildList {
            if (st.underline) add(TextDecoration.Underline)
            if (st.strike) add(TextDecoration.LineThrough)
        }
        addStyle(
            style = SpanStyle(
                color = finalFg,
                background = bg,
                fontWeight = if (st.bold) FontWeight.Bold else null,
                fontStyle = if (st.italic) FontStyle.Italic else null,
                textDecoration = if (decorations.isEmpty()) null else TextDecoration.combine(decorations),
            ),
            start = start,
            end = end,
        )
    }
}
