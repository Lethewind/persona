package persona.spacepro.ui

import androidx.compose.foundation.layout.Arrangement
import androidx.compose.foundation.layout.Box
import androidx.compose.foundation.layout.Column
import androidx.compose.foundation.layout.Row
import androidx.compose.foundation.layout.fillMaxHeight
import androidx.compose.foundation.layout.fillMaxSize
import androidx.compose.foundation.layout.fillMaxWidth
import androidx.compose.foundation.layout.padding
import androidx.compose.foundation.layout.size
import androidx.compose.runtime.Composable
import androidx.compose.runtime.DisposableEffect
import androidx.compose.runtime.collectAsState
import androidx.compose.runtime.getValue
import androidx.compose.runtime.mutableStateOf
import androidx.compose.runtime.remember
import androidx.compose.runtime.setValue
import androidx.compose.ui.Alignment
import androidx.compose.ui.Modifier
import androidx.compose.ui.focus.onFocusChanged
import androidx.compose.ui.input.key.KeyEventType
import androidx.compose.ui.input.key.onPreviewKeyEvent
import androidx.compose.ui.input.key.type
import androidx.compose.ui.platform.LocalContext
import androidx.compose.ui.platform.LocalView
import androidx.compose.ui.res.painterResource
import androidx.compose.ui.res.stringResource
import androidx.compose.ui.unit.dp
import com.pico.spatial.ui.design.Button
import com.pico.spatial.ui.design.ButtonDefaults
import com.pico.spatial.ui.design.Divider
import com.pico.spatial.ui.design.Icon
import com.pico.spatial.ui.design.PicoTheme
import com.pico.spatial.ui.design.Text
import com.pico.spatial.ui.design.TitleBar
import kotlinx.coroutines.flow.distinctUntilChanged
import kotlinx.coroutines.flow.map
import persona.core.contracts.AgentState
import persona.spacepro.R
import persona.spacepro.state.DetachedWindowBinding
import persona.spacepro.state.DetachedWindowShortcutAction
import persona.spacepro.state.SpatialAppController
import persona.spacepro.state.SpatialKeyboardShortcuts
import persona.spacepro.state.TerminalPanelRole
import persona.spacepro.state.toDetachedAgentWindowSlice

/**
 * Independent pop-out spatial WindowContainer (`persona_agent_window`) for a single live Agent:
 * pairs the agent conversation + approval deck on the left with its live VT terminal on the right,
 * with consistent WeChat/Persona inline dictation and 1-pinch Interrupt support.
 */
@Composable
fun DetachedAgentWindow(
    controller: SpatialAppController,
    bundleMachineId: String?,
    bundleSessionId: String?,
    modifier: Modifier = Modifier,
) {
    // Resolved once per window: later pop-outs or selection changes must never retarget this window (#21529).
    val binding = remember(controller, bundleMachineId, bundleSessionId) {
        DetachedWindowBinding.resolve(bundleMachineId, bundleSessionId, controller.state.value.poppedAgentWindowKey)
    }
    val targetKey = binding.key
    val initialSlice = remember(controller, targetKey) {
        controller.state.value.toDetachedAgentWindowSlice(targetKey)
    }
    val sliceFlow = remember(controller, targetKey) {
        controller.state.map { it.toDetachedAgentWindowSlice(targetKey) }.distinctUntilChanged()
    }
    val slice by sliceFlow.collectAsState(initial = initialSlice)
    val state = remember(slice) { slice.toScopedUiState() }
    val palette = LocalSpatialPalette.current
    val context = LocalContext.current
    val hostView = LocalView.current
    val photoActions = remember(controller, context) {
        PhotoComposerActions(
            onAttach = { key -> controller.attachPhoto(context, key) },
            onRemove = controller::removePendingPhoto,
            onRetry = { key, id -> controller.retryPendingPhoto(context, key, id) },
        )
    }
    val starredActions = remember(controller) {
        StarredMessageActions(
            onToggleStar = controller::toggleMessageStar,
            onUnstarSnapshot = controller::unstarSnapshot,
            onRefreshList = controller::refreshStarredList,
            onRetryError = controller::retryStarredMutationOrRefresh,
            onOpenSnapshot = controller::openStarredSnapshot,
        )
    }
    val session = slice.session
    val computer = slice.computer
    var terminalFocused by remember(targetKey) { mutableStateOf(false) }
    var lifecycleTrayOpen by remember(targetKey) { mutableStateOf(false) }
    val lifecycleActions = remember(controller) {
        AgentLifecycleActions(
            onTogglePin = controller::toggleAgentPin,
            onToggleMute = controller::toggleAgentMute,
            onRename = controller::renameAgentSession,
            onFork = controller::forkAgentSession,
            onArchive = controller::archiveAgentSession,
            onCloseSession = controller::closeAgentSession,
            onDeleteSession = controller::deleteAgentSession,
            onRefreshArchived = { controller.refreshArchivedAgentSessions() },
            onRestoreArchived = controller::restoreArchivedAgentSession,
            onRefreshSnapshot = controller::verifyUncertainAgentSession,
            onDismissError = controller::dismissAgentLifecycleError,
        )
    }

    DisposableEffect(targetKey) {
        if (targetKey != null) {
            controller.attachDetachedAgentWindow(targetKey)
        }
        onDispose {
            if (targetKey != null) {
                controller.detachAgentWindow(targetKey)
            }
        }
    }

    Column(
        modifier = modifier
            .fillMaxSize()
            .adaptiveGlassSurface(fill = palette.windowGlass, rim = palette.rimLight, radius = SpatialTokens.WindowRadius)
            .onPreviewKeyEvent { event ->
                if (event.type != KeyEventType.KeyDown || targetKey == null) return@onPreviewKeyEvent false
                val native = event.nativeKeyEvent
                val canDismiss = slice.activeDictationForSession ||
                    slice.sessionReview?.pickerOpen == true ||
                    lifecycleTrayOpen
                val action = SpatialKeyboardShortcuts.resolveDetached(
                    keyCode = native.keyCode,
                    metaPressed = native.isMetaPressed,
                    ctrlPressed = native.isCtrlPressed,
                    altPressed = native.isAltPressed,
                    shiftPressed = native.isShiftPressed,
                    terminalActive = terminalFocused,
                    canDismissLayer = canDismiss,
                ) ?: return@onPreviewKeyEvent false
                when (action) {
                    DetachedWindowShortcutAction.DismissTopLayer -> {
                        if (slice.activeDictationForSession) controller.cancelInlineDictation()
                        else if (lifecycleTrayOpen) lifecycleTrayOpen = false
                        else if (slice.sessionReview?.pickerOpen == true) controller.closeSessionReviewPicker(targetKey)
                    }
                    DetachedWindowShortcutAction.ToggleDictation -> {
                        if (slice.activeDictationForSession) controller.stopInlineDictation(sendNow = false)
                        else controller.startInlineDictation(context, targetKey, hostView)
                    }
                }
                true
            },
    ) {
        TitleBar(
            title = {
                Column(verticalArrangement = Arrangement.spacedBy(2.dp)) {
                    Text(
                        text = session?.displayTitle ?: stringResource(R.string.spacepro_nav_agents),
                        style = spatialTitleStyle(),
                        maxLines = 1,
                    )
                    val meta = listOfNotNull(
                        computer?.displayName,
                        session?.agentLabel?.takeIf(String::isNotBlank),
                        session?.branch?.takeIf(String::isNotBlank),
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
            },
            trailingActions = {
                session?.let { s ->
                    Row(
                        verticalAlignment = Alignment.CenterVertically,
                        horizontalArrangement = Arrangement.spacedBy(SpatialTokens.GapMin),
                    ) {
                        Row(
                            verticalAlignment = Alignment.CenterVertically,
                            horizontalArrangement = Arrangement.spacedBy(8.dp),
                        ) {
                            StatusDot(
                                color = agentStateDotColor(s.foldedState),
                                size = 9.dp,
                            )
                            Text(
                                text = stringResource(agentStateLabelRes(s.foldedState)),
                                style = spatialMetaStyle(),
                                color = agentStateColor(s.foldedState),
                                maxLines = 1,
                            )
                        }
                        val machine = computer?.takeIf { AgentToolbar.Detached.remoteScreen }
                        if (machine != null && machine.online) {
                            SpatialSecondaryIconButton(
                                onClick = { controller.openRemoteScreenWindow(context, machine) },
                                modifier = Modifier.spatialCompactHitTarget(),
                            ) {
                                Icon(
                                    painter = painterResource(R.drawable.ic_spacepro_screen),
                                    contentDescription = stringResource(R.string.spacepro_open_remote_screen),
                                    modifier = Modifier.size(20.dp),
                                )
                            }
                        }
                        SpatialAgentLifecycleHeaderAction(
                            session = s,
                            expanded = lifecycleTrayOpen,
                            onToggleExpanded = { lifecycleTrayOpen = !lifecycleTrayOpen },
                        )
                        SpatialSessionReviewHeaderAction(
                            toolbar = AgentToolbar.Detached,
                            state = state,
                            session = s,
                            onTogglePicker = { controller.toggleSessionReviewPicker(s.key) },
                        )
                        if (s.foldedState == AgentState.Working) {
                            Button(
                                onClick = { controller.interruptSession(s.key) },
                                size = ButtonDefaults.Regular,
                                modifier = Modifier.spatialCompactHitTarget(),
                                colors = ButtonDefaults.buttonColors(
                                    containerColor = palette.dangerContainer,
                                    contentColor = palette.dangerAccent,
                                ),
                                leadingIcon = {
                                    SpatialLeadingIcon(R.drawable.ic_spacepro_stop, tint = palette.dangerAccent)
                                },
                            ) {
                                Text(
                                    text = stringResource(R.string.spacepro_interrupt),
                                    style = spatialMetaStyle(),
                                    maxLines = 1,
                                )
                            }
                        }
                    }
                }
            },
        )

        if (session == null) {
            Box(modifier = Modifier.weight(1f).fillMaxWidth().padding(32.dp), contentAlignment = Alignment.Center) {
                Text(
                    text = stringResource(
                        if (binding is DetachedWindowBinding.Binding.Unbound) R.string.spacepro_detached_window_unbound
                        else R.string.spacepro_no_agents,
                    ),
                    style = spatialBodyStyle(),
                    color = PicoTheme.colorScheme.labelSecondary,
                )
            }
            return
        }

        val detachedNotice = state.bannerNotice?.let { localizedNotice(it) }
            ?: state.approvalReceipt?.takeIf { it.sessionKey == session.key }?.let { formatApprovalReceipt(it) }
        if (detachedNotice != null) {
            NoticeStrip(
                notice = detachedNotice,
                onDismiss = {
                    if (state.bannerNotice != null) controller.dismissBannerNotice()
                    else controller.dismissApprovalReceipt()
                },
            )
        }

        val pendingForSession = state.actionableInteractions.filter { it.sessionKey == session.key }
        SpatialAgentLifecycleTray(
            expanded = lifecycleTrayOpen,
            state = state,
            session = session,
            actions = lifecycleActions,
            modifier = Modifier.padding(top = SpatialTokens.GapCozy),
        )
        SpatialSessionReviewPickerBar(
            state = state,
            session = session,
            onRefresh = { controller.refreshSessionReview(session.key) },
            onStartReview = { req -> controller.startSessionReview(session.key, req) },
            onClose = { controller.closeSessionReviewPicker(session.key) },
            modifier = Modifier.padding(top = SpatialTokens.GapCozy),
        )
        Row(
            modifier = Modifier
                .weight(1f)
                .fillMaxWidth()
                .padding(SpatialTokens.CardInset)
                .readingSurface(fill = palette.canvasSurface),
            horizontalArrangement = Arrangement.spacedBy(SpatialTokens.GapMin),
        ) {
            Column(modifier = Modifier.weight(1f).fillMaxHeight()) {
                if (pendingForSession.isNotEmpty()) {
                    Box(modifier = Modifier.weight(0.45f).fillMaxWidth()) {
                        PendingApprovalList(
                            interactions = pendingForSession,
                            reviewedPlanIds = state.reviewedPlanIds,
                            resolvingInteractionIds = state.resolvingInteractionIds,
                            interactionAckResetGenerations = state.interactionAckResetGenerations,
                            onMarkPlanRead = controller::markPlanReviewed,
                            onResolve = controller::resolveInteraction,
                            onQuickReply = controller::sendQuickPrompt,
                        )
                    }
                    Divider(modifier = Modifier.fillMaxWidth())
                }
                Box(modifier = Modifier.weight(1f).fillMaxWidth()) {
                    ConversationPane(
                        session = session,
                        state = state,
                        voiceMeterFlow = controller.voiceMeter,
                        composerPlaceholder = stringResource(R.string.spacepro_agent_composer_placeholder),
                        onStartDictation = { view -> controller.startInlineDictation(context, session.key, view) },
                        onStopDictation = controller::stopInlineDictation,
                        onCancelDictation = controller::cancelInlineDictation,
                        onUpdateDraft = controller::updateDraft,
                        onSendMessage = controller::sendMessage,
                        onSendQuickPrompt = controller::sendQuickPrompt,
                        onToggleToolGroup = controller::toggleToolGroupExpanded,
                        onRetryItems = controller::retrySessionItems,
                        onLoadChatImage = controller::loadChatImage,
                        photoActions = photoActions,
                        starredActions = starredActions,
                        onClearHighlightedMessage = controller::clearHighlightedMessage,
                    )
                }
            }

            Box(
                modifier = Modifier
                    .weight(0.95f)
                    .fillMaxHeight()
                    .onFocusChanged { terminalFocused = it.hasFocus },
            ) {
                LiveTerminalPanel(
                    sessionKey = session.key,
                    role = TerminalPanelRole.Detached,
                    state = state,
                    onSendTerminalKeys = controller::sendTerminalKeys,
                    onTerminalViewport = controller::setTerminalViewport,
                    onTerminalPanelGone = controller::releaseTerminalViewport,
                )
            }
        }
    }
}
