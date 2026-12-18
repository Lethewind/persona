package persona.spacepro.ui

import androidx.annotation.DrawableRes
import androidx.compose.animation.AnimatedVisibility
import androidx.compose.animation.Crossfade
import androidx.compose.animation.core.MutableTransitionState
import androidx.compose.animation.core.tween
import androidx.compose.animation.expandHorizontally
import androidx.compose.animation.fadeIn
import androidx.compose.animation.fadeOut
import androidx.compose.animation.shrinkHorizontally
import androidx.compose.foundation.background
import androidx.compose.foundation.clickable
import androidx.compose.foundation.isSystemInDarkTheme
import androidx.compose.foundation.layout.Arrangement
import androidx.compose.foundation.layout.Box
import androidx.compose.foundation.layout.Column
import androidx.compose.foundation.layout.PaddingValues
import androidx.compose.foundation.layout.Row
import androidx.compose.foundation.layout.Spacer
import androidx.compose.foundation.layout.defaultMinSize
import androidx.compose.foundation.layout.fillMaxHeight
import androidx.compose.foundation.layout.fillMaxSize
import androidx.compose.foundation.layout.fillMaxWidth
import androidx.compose.foundation.layout.height
import androidx.compose.foundation.layout.padding
import androidx.compose.foundation.layout.size
import androidx.compose.foundation.layout.width
import androidx.compose.foundation.lazy.LazyColumn
import androidx.compose.foundation.lazy.items
import androidx.compose.foundation.shape.CircleShape
import androidx.compose.foundation.shape.RoundedCornerShape
import androidx.compose.runtime.Composable
import androidx.compose.runtime.CompositionLocalProvider
import androidx.compose.runtime.LaunchedEffect
import androidx.compose.runtime.collectAsState
import androidx.compose.runtime.getValue
import androidx.compose.runtime.mutableStateOf
import androidx.compose.runtime.remember
import androidx.compose.runtime.saveable.rememberSaveable
import androidx.compose.runtime.setValue
import androidx.compose.ui.Alignment
import androidx.compose.ui.Modifier
import androidx.compose.ui.draw.clip
import androidx.compose.ui.graphics.Color
import androidx.compose.ui.input.key.KeyEventType
import androidx.compose.ui.input.key.onPreviewKeyEvent
import androidx.compose.ui.input.key.type
import androidx.compose.ui.platform.LocalContext
import androidx.compose.ui.platform.LocalLayoutDirection
import androidx.compose.ui.platform.LocalView
import androidx.compose.ui.res.painterResource
import androidx.compose.ui.res.stringResource
import androidx.compose.ui.semantics.Role
import androidx.compose.ui.semantics.clearAndSetSemantics
import androidx.compose.ui.semantics.contentDescription
import androidx.compose.ui.semantics.hideFromAccessibility
import androidx.compose.ui.semantics.role
import androidx.compose.ui.semantics.semantics
import androidx.compose.ui.text.style.TextOverflow
import androidx.compose.ui.unit.LayoutDirection
import androidx.compose.ui.unit.dp
import com.pico.spatial.ui.design.Button
import com.pico.spatial.ui.design.ButtonDefaults
import com.pico.spatial.ui.design.Divider
import com.pico.spatial.ui.design.Icon
import com.pico.spatial.ui.design.LocalContentColor
import com.pico.spatial.ui.design.NumberBadge
import com.pico.spatial.ui.design.PicoTheme
import com.pico.spatial.ui.design.Text
import com.pico.spatial.ui.design.TitleBar
import com.pico.spatial.ui.design.windows.Subwindow
import com.pico.spatial.ui.design.windows.SubwindowPlacement
import com.pico.spatial.ui.design.windows.TabBar
import com.pico.spatial.ui.design.windows.Toolbar
import com.pico.spatial.ui.foundation.hover.spatialHoverEffect
import com.pico.spatial.ui.platform.ViewPoint
import kotlinx.coroutines.delay
import persona.core.contracts.Machine
import persona.spacepro.R
import persona.spacepro.hooks.PicoOsHooks
import persona.spacepro.pairing.QrPairingScanActivity
import persona.spacepro.state.HubWebDestination
import persona.spacepro.state.PrimaryDestination
import persona.spacepro.state.SettingsSection
import persona.spacepro.state.SpatialAppController
import persona.spacepro.state.SpatialKeyboardShortcuts
import persona.spacepro.state.SpatialShortcutAction
import persona.spacepro.state.SpatialUiState
import persona.spacepro.state.SubwindowTab
import persona.spacepro.state.SubwindowMode
import persona.spacepro.state.WorkspaceMode
import persona.spacepro.tunnel.SshTunnelForm

private enum class MainContentSlot {
    Connect,
    Session,
    Settings,
    WebParity,
    Assistant,
    Agents,
}

@Composable
fun MainCockpitWindow(
    controller: SpatialAppController,
    modifier: Modifier = Modifier,
) {
    val state by controller.state.collectAsState()
    CockpitContent(
        state = state,
        controller = controller,
        modifier = modifier,
    )
}

@Composable
private fun CockpitContent(
    state: SpatialUiState,
    controller: SpatialAppController,
    modifier: Modifier,
) {
    val context = LocalContext.current
    val hostView = LocalView.current
    val palette = LocalSpatialPalette.current
    val isRtl = LocalLayoutDirection.current == LayoutDirection.Rtl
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
    val followPoints = remember(isRtl) {
        setOf(ViewPoint.Front, if (isRtl) ViewPoint.Right else ViewPoint.Left)
    }

    val activeSlot = when {
        state.settingsOpen -> MainContentSlot.Settings
        state.workspaceMode == WorkspaceMode.Unpaired -> MainContentSlot.Connect
        state.primaryDestination == PrimaryDestination.Agents && state.subwindowMode is SubwindowMode.AgentInspector -> MainContentSlot.Session
        state.primaryDestination == PrimaryDestination.Assistant && state.activeWebDestination != null ->
            MainContentSlot.WebParity
        state.primaryDestination == PrimaryDestination.Assistant -> MainContentSlot.Assistant
        else -> MainContentSlot.Agents
    }

    val terminalFocused = activeSlot == MainContentSlot.Session &&
        (state.subwindowMode as? SubwindowMode.AgentInspector)?.tab == SubwindowTab.Terminal
    val canDismissLayer = state.quickSwitcherOpen ||
        state.subwindowMode != SubwindowMode.None ||
        state.settingsOpen ||
        state.activeWebDestination != null

    // Keep the cockpit mounted, but exclude every spatial root until the switcher finishes fading out.
    val switcher = remember { MutableTransitionState(false) }
    switcher.targetState = state.quickSwitcherAvailable && state.quickSwitcherOpen
    val cockpitSemantics = if (switcher.currentState || !switcher.isIdle) {
        Modifier.clearAndSetSemantics { hideFromAccessibility() }
    } else {
        Modifier
    }

    Box(
        modifier = modifier
            .fillMaxSize()
            .adaptiveGlassSurface(
                fill = palette.windowGlass,
                rim = palette.rimLight,
                radius = SpatialTokens.WindowRadius,
            )
            .onPreviewKeyEvent { event ->
                if (event.type != KeyEventType.KeyDown) return@onPreviewKeyEvent false
                val native = event.nativeKeyEvent
                val action = SpatialKeyboardShortcuts.resolve(
                    keyCode = native.keyCode,
                    metaPressed = native.isMetaPressed,
                    ctrlPressed = native.isCtrlPressed,
                    altPressed = native.isAltPressed,
                    shiftPressed = native.isShiftPressed,
                    terminalActive = terminalFocused,
                    canDismissLayer = canDismissLayer,
                ) ?: return@onPreviewKeyEvent false
                when (action) {
                    SpatialShortcutAction.ToggleQuickSwitcher -> controller.toggleQuickSwitcher()
                    SpatialShortcutAction.OpenAssistant -> {
                        controller.closeQuickSwitcher()
                        controller.selectPrimaryDestination(PrimaryDestination.Assistant)
                    }
                    SpatialShortcutAction.OpenAgents -> {
                        controller.closeQuickSwitcher()
                        controller.selectPrimaryDestination(PrimaryDestination.Agents)
                    }
                    SpatialShortcutAction.OpenSettings -> {
                        controller.closeQuickSwitcher()
                        controller.openSettings(SettingsSection.Connection)
                    }
                    SpatialShortcutAction.ToggleSidebar -> controller.toggleSidebarCollapsed(context)
                    SpatialShortcutAction.NewAssistantChat -> {
                        controller.closeQuickSwitcher()
                        controller.createNewAssistantChat()
                    }
                    SpatialShortcutAction.ToggleDictation -> {
                        if (state.activeDictationSessionKey != null) {
                            controller.stopInlineDictation(sendNow = false)
                        } else {
                            state.activeConversationSession?.key?.let { key ->
                                controller.startInlineDictation(context, key, hostView)
                            }
                        }
                    }
                    SpatialShortcutAction.DismissTopLayer -> {
                        val _ = controller.handleBackNavigation()
                    }
                }
                true
            },
    ) {
        val reduceMotion = LocalSpatialReduceMotion.current
        Row(modifier = cockpitSemantics.fillMaxSize()) {
            AnimatedVisibility(
                visible = state.workspaceMode != WorkspaceMode.Unpaired && !state.sidebarCollapsed,
                enter = SpatialMotion.sidebarEnter(reduceMotion),
                exit = SpatialMotion.sidebarExit(reduceMotion),
            ) {
                CockpitContextPane(
                    state = state,
                    controller = controller,
                    onOpenRemoteScreen = { machine -> controller.openRemoteScreenWindow(context, machine) },
                )
            }

            Column(
                modifier = Modifier
                    .weight(1f)
                    .fillMaxHeight()
                    .padding(SpatialTokens.CardInset)
                    .clip(RoundedCornerShape(SpatialTokens.CardRadius))
                    .background(palette.canvasSurface),
            ) {
                if (activeSlot != MainContentSlot.Session && activeSlot != MainContentSlot.Connect) CockpitTitleBar(
                    state = state,
                    activeSlot = activeSlot,
                    onCloseSettings = controller::closeSettings,
                    onCloseWebDestination = { controller.openHubWebDestination(null) },
                    onExitDemo = controller::exitDemo,
                    onOpenQuickSwitcher = controller::openQuickSwitcher,
                    onOverview = {
                        if (state.overviewWindowOpen) PicoOsHooks.recallOverviewWindow(context)
                        else PicoOsHooks.openOverviewWindow(context)
                    },
                    onToggleSidebar = { controller.toggleSidebarCollapsed(context) },
                )

                // Hub notices first; a photo problem (#21529) or permission receipt shows in the same strip.
                val photoNoticeText = state.photoNotice?.let { stringResource(photoFailureTextRes(it)) }
                val receiptNoticeText = state.approvalReceipt?.let { formatApprovalReceipt(it) }
                val notice = state.bannerNotice?.let { localizedNotice(it) } ?: photoNoticeText ?: receiptNoticeText
                AnimatedVisibility(
                    visible = notice != null,
                    enter = SpatialMotion.revealEnter(reduceMotion),
                    exit = SpatialMotion.revealExit(reduceMotion),
                ) {
                    notice?.let {
                        NoticeStrip(notice = it, onDismiss = controller::dismissBannerNotice)
                    }
                }

                val liveCompat = (state.workspaceMode as? WorkspaceMode.Live)
                    ?.connectionState
                    ?.spatialPresentation()
                    ?.takeIf { it.isCompatibilityBlocked }
                if (liveCompat != null &&
                    activeSlot != MainContentSlot.Settings &&
                    activeSlot != MainContentSlot.Agents
                ) {
                    SpatialConnectionWarningBanner(
                        presentation = liveCompat,
                        modifier = Modifier.padding(horizontal = 24.dp, vertical = 6.dp),
                    )
                }

                Box(modifier = Modifier.weight(1f).fillMaxWidth()) {
                    Crossfade(
                        targetState = activeSlot,
                        animationSpec = tween(durationMillis = 180),
                        label = "main_slot_crossfade",
                    ) { slot ->
                        when (slot) {
                            MainContentSlot.Session -> {
                                val mode = state.subwindowMode as? SubwindowMode.AgentInspector
                                if (mode != null) CockpitDetail(state, controller, mode, photoActions, onClose = controller::closeSubwindow)
                            }
                            MainContentSlot.Connect -> ConnectionWelcome(
                                state = state,
                                onConnect = { controller.connectDetectedLocalHub(context) },
                                onRetry = controller::probeLocalMacHub,
                                onOtherMethods = controller::openManualPairingSettings,
                            )
                            MainContentSlot.Settings -> {
                                val sshTunnel by controller.sshTunnelView.collectAsState(initial = SshTunnelForm())
                                val sshActions = remember(controller) {
                                    SshTunnelActions(
                                        onOpen = controller::loadSshKey,
                                        onEdit = { field, value ->
                                            when (field) {
                                                SshField.Host -> controller.editSshTunnel(host = value)
                                                SshField.Port -> controller.editSshTunnel(port = value)
                                                SshField.User -> controller.editSshTunnel(user = value)
                                                SshField.TargetHost -> controller.editSshTunnel(targetHost = value)
                                                SshField.TargetPort -> controller.editSshTunnel(targetPort = value)
                                            }
                                        },
                                        onAlways = controller::setSshAlways,
                                        onTestAndSave = controller::testAndSaveSshTunnel,
                                        onDismissQuestion = controller::dismissSshQuestion,
                                        onDelete = controller::deleteSshTunnel,
                                    )
                                }
                                SettingsPane(
                                state = state,
                                onSelectSection = controller::selectSettingsSection,
                                onUpdateLink = controller::updatePairingLinkInput,
                                onUpdateToken = controller::updatePairingTokenInput,
                                onConnectHub = { controller.pairFromInputs(context) },
                                onConnectDetectedLocalHub = { controller.connectDetectedLocalHub(context) },
                                onRetryLocalProbe = controller::probeLocalMacHub,
                                onStartPasswordLogin = { address -> controller.startPasswordLogin(context, address) },
                                onDisconnectHub = { controller.disconnectHub(context) },
                                onReconnect = controller::reconnectHub,
                                onConfirmPendingPairLink = { controller.confirmPendingPairLink(context) },
                                onDismissPendingPairLink = controller::dismissPendingPairLink,
                                onScanQr = { QrPairingScanActivity.launch(context) },
                                onExitDemo = controller::exitDemo,
                                onSelectLanguage = { tag -> controller.setLanguageSelection(context, tag) },
                                onSelectAppearance = { appearance -> controller.setSpatialAppearance(context, appearance) },
                                onLaunchSystemQr = {
                                    if (!PicoOsHooks.launchPicoSystemQrCenter(context)) {
                                        QrPairingScanActivity.launch(context)
                                    }
                                },
                                onOpenVoiceOrb = { PicoOsHooks.openVoiceOrbWindow(context) },
                                sshTunnel = sshTunnel,
                                sshActions = sshActions,
                                prepareWebViewSession = controller::prepareWebViewSession,
                            )
                            }

                            MainContentSlot.WebParity -> {
                                val dest = state.activeWebDestination ?: HubWebDestination.Inbox
                                if (!state.forceWebParity && dest in NativeSpatialWorkbenchDestinations) {
                                    SpatialWorkbenchPane(
                                        destination = dest,
                                        state = state,
                                        onRefresh = controller::refreshHubParity,
                                        onOpenWebView = { controller.openHubWebDestination(dest, forceWeb = true) },
                                        onToggleInboxDone = controller::setInboxItemDone,
                                        onCreateTodo = controller::createTodo,
                                        onToggleTodoDone = controller::setTodoDone,
                                        onRetryTodo = controller::retryTodoTask,
                                        onOpenAgentSession = { key ->
                                            controller.openHubWebDestination(null)
                                            controller.openAgentInSubwindow(key, SubwindowTab.Chat)
                                        },
                                        onOpenComputerSessions = { machineId ->
                                            controller.openHubWebDestination(null)
                                            controller.selectPrimaryDestination(PrimaryDestination.Agents)
                                            controller.selectMachineFilter(machineId)
                                        },
                                        onOpenRemoteScreen = { machine -> controller.openRemoteScreenWindow(context, machine) },
                                        onStartQuickAgentOnMachine = { machineId ->
                                            controller.openHubWebDestination(null)
                                            controller.startQuickAgentSession(machineId = machineId)
                                        },
                                        onSelectKnowledgeKind = controller::selectKnowledgeKind,
                                        onRefreshKnowledge = controller::refreshKnowledge,
                                        onKnowledgeSearchChange = controller::updateKnowledgeSearch,
                                        onOpenKnowledgeEntry = controller::openKnowledgeEntry,
                                        onCloseKnowledgeEntry = controller::closeKnowledgeEntry,
                                        onLoadInboxThread = controller::loadInboxThread,
                                        onReplyInboxItem = controller::replyToInboxItem,
                                        onLoadInboxDoneHistory = controller::loadInboxDoneHistory,
                                        onAnswerTodoAsk = controller::answerTodoAsk,
                                        onStartTodoPlan = controller::startTodoPlan,
                                        onDismissTodoPlan = controller::dismissTodoPlan,
                                        onAcceptTodoDelivery = controller::acceptTodoDelivery,
                                        onRequestSecondOpinion = { targetKey, req ->
                                            controller.requestSecondOpinion(targetKey, req)
                                        },
                                    )
                                } else {
                                    HubParityWebPane(
                                        destination = dest,
                                        state = state,
                                        onOpenNativeView = if (dest in NativeSpatialWorkbenchDestinations) {
                                            { controller.openHubWebDestination(dest, forceWeb = false) }
                                        } else null,
                                        onOpenConnectionSettings = {
                                            controller.openHubWebDestination(null)
                                            controller.openSettings(SettingsSection.Connection)
                                        },
                                        prepareWebViewSession = controller::prepareWebViewSession,
                                    )
                                }
                            }

                            MainContentSlot.Assistant -> AssistantPane(
                                state = state,
                                voiceMeterFlow = controller.voiceMeter,
                                onStartDictation = { key, view -> controller.startInlineDictation(context, key, view) },
                                onStopDictation = controller::stopInlineDictation,
                                onCancelDictation = controller::cancelInlineDictation,
                                onUpdateDraft = controller::updateDraft,
                                onSendMessage = controller::sendMessage,
                                onSendQuickPrompt = controller::sendQuickPrompt,
                                onToggleToolGroup = controller::toggleToolGroupExpanded,
                                onRetryItems = controller::retrySessionItems,
                                onLoadChatImage = controller::loadChatImage,
                                photoActions = photoActions,
                                savedPromptActions = remember(controller) {
                                    SavedPromptActions(
                                        onRefresh = controller::refreshSavedPrompts,
                                        onSave = controller::saveSavedPrompt,
                                        onDelete = { id, expectedName, expectedText ->
                                            controller.deleteSavedPrompt(id, expectedName, expectedText)
                                        },
                                        onMove = controller::moveSavedPrompt,
                                    )
                                },
                                starredActions = starredActions,
                                onClearHighlightedMessage = controller::clearHighlightedMessage,
                            )

                            MainContentSlot.Agents -> AgentsPane(
                                state = state,
                                onSelectFilter = controller::selectAgentFilter,
                                onInspectSession = { key -> controller.openAgentInSubwindow(key, SubwindowTab.Chat) },
                                onPopOutSession = { key -> controller.popOutAgentWindow(context, key) },
                                onOpenRemoteScreen = { machine -> controller.openRemoteScreenWindow(context, machine) },
                                loadLaunchers = controller::quickAgentLaunchers,
                                onStartQuickAgent = { machineId, launcher ->
                                    controller.startQuickAgentSession(machineId, launcher.agentType, launcherName = launcher.name)
                                },
                                onOpenConnectionSettings = controller::openManualPairingSettings,
                                onRefreshArchivedSessions = { controller.refreshArchivedAgentSessions() },
                                onRestoreArchivedSession = controller::restoreArchivedAgentSession,
                            )
                        }
                    }
                }
            }
        }

        // Super Rule 3 & docs/apple/vision.md: Assistant and Agents are the only primary destinations in TabBar.
        // PICO OS TabBar's own glass pill follows OS dark mode, so unselected icon ink tracks system dark theme.
        val assistantTabLabel = stringResource(R.string.spacepro_nav_assistant)
        val agentsTabLabel = stringResource(R.string.spacepro_nav_agents)
        val assistantSelected = !state.settingsOpen && state.primaryDestination == PrimaryDestination.Assistant
        val agentsSelected = !state.settingsOpen && state.primaryDestination == PrimaryDestination.Agents
        val unselectedTabInk = if (isSystemInDarkTheme()) Color(0xFFF2F2F2) else Color(0xFF1A1C20)
        if (state.workspaceMode != WorkspaceMode.Unpaired) TabBar(followViewpoints = followPoints) {
            item(
                selected = assistantSelected,
                onClick = {
                    controller.selectPrimaryDestination(PrimaryDestination.Assistant)
                },
                modifier = cockpitSemantics.semantics(mergeDescendants = true) {
                    contentDescription = assistantTabLabel
                    role = Role.Tab
                },
                mainContent = {
                    Icon(
                        painter = painterResource(R.drawable.ic_spacepro_assistant),
                        contentDescription = null,
                        tint = if (assistantSelected) Color.White else unselectedTabInk,
                    )
                },
                badge = if (state.assistantNeedsYouCount > 0) {
                    { NumberBadge(number = state.assistantNeedsYouCount, modifier = cockpitSemantics) }
                } else null,
                supportContent = { Text(text = assistantTabLabel, style = spatialMetaStyle()) },
            )
            item(
                selected = agentsSelected,
                onClick = {
                    controller.selectPrimaryDestination(PrimaryDestination.Agents)
                },
                modifier = cockpitSemantics.semantics(mergeDescendants = true) {
                    contentDescription = agentsTabLabel
                    role = Role.Tab
                },
                mainContent = {
                    Icon(
                        painter = painterResource(R.drawable.ic_spacepro_agents),
                        contentDescription = null,
                        tint = if (agentsSelected) Color.White else unselectedTabInk,
                    )
                },
                badge = if (state.agentNeedsYouCount > 0) {
                    { NumberBadge(number = state.agentNeedsYouCount, modifier = cockpitSemantics) }
                } else null,
                supportContent = { Text(text = agentsTabLabel, style = spatialMetaStyle()) },
            )
        }

        if (state.subwindowMode is SubwindowMode.NeedsYouReviewer) {
            Subwindow(
                followViewpoints = setOf(ViewPoint.Front, ViewPoint.Right),
                placement = SubwindowPlacement.Right,
            ) {
                Box(modifier = cockpitSemantics) {
                    CockpitDetail(state, controller, state.subwindowMode, photoActions, onClose = controller::closeSubwindow)
                }
            }
        }

        // Canonical Persona visionOS / PICO OS 6 bottom "Needs You" ornament (hidden when count == 0).
        VisionNeedsYouOrnament(
            modifier = cockpitSemantics,
            waitingCount = state.needsYouCount,
            followPoints = followPoints,
            onGo = controller::reviewNextNeedsYou,
        )

        AnimatedVisibility(
            visibleState = switcher,
            enter = SpatialMotion.fadeEnter(reduceMotion, durationMillis = 150),
            exit = SpatialMotion.fadeExit(reduceMotion, durationMillis = 120),
        ) {
            SpatialQuickSwitcherOverlay(
                state = state,
                savedWorkspace = state.savedWorkspace,
                onDismiss = controller::closeQuickSwitcher,
                onSearchChats = controller::searchAssistantChats,
                onSelect = { target ->
                    controller.closeQuickSwitcher()
                    when (target) {
                        is QuickSwitchTarget.RestoreWorkspace -> {
                            val _ = controller.restoreSavedWorkspace(context)
                        }
                        is QuickSwitchTarget.AssistantChat -> {
                            controller.selectPrimaryDestination(PrimaryDestination.Assistant)
                            controller.selectAssistantSession(target.session.key)
                        }
                        is QuickSwitchTarget.RemoteChatHit -> {
                            controller.openAssistantSearchResult(
                                sessionKey = target.sessionKey,
                                title = target.title,
                                updatedAt = target.updatedAt,
                            )
                        }
                        is QuickSwitchTarget.AgentSession -> {
                            controller.openAgentInSubwindow(target.session.key, SubwindowTab.Chat)
                        }
                        is QuickSwitchTarget.Workbench -> {
                            controller.selectPrimaryDestination(PrimaryDestination.Assistant)
                            controller.openHubWebDestination(target.destination)
                        }
                        is QuickSwitchTarget.RemoteScreen -> {
                            controller.openRemoteScreenWindow(context, target.machine)
                        }
                        is QuickSwitchTarget.StarredMessage -> {
                            controller.openStarredSnapshot(target.snapshot)
                        }
                    }
                },
            )
        }
    }
}

@Composable
private fun CockpitDetail(
    state: SpatialUiState,
    controller: SpatialAppController,
    mode: SubwindowMode,
    photoActions: PhotoComposerActions,
    onClose: () -> Unit,
) {
    val context = LocalContext.current
    CompanionSubwindowContent(
        state = state,
        voiceMeterFlow = controller.voiceMeter,
        mode = mode,
        onClose = onClose,
        onSwitchTab = controller::switchSubwindowTab,
        onPopOutAgent = { key -> controller.popOutAgentWindow(context, key) },
        onOpenRemoteScreen = { machine -> controller.openRemoteScreenWindow(context, machine) },
        onInterruptSession = controller::interruptSession,
        onSendTerminalKeys = controller::sendTerminalKeys,
        onTerminalViewport = controller::setTerminalViewport,
        onTerminalPanelGone = controller::releaseTerminalViewport,
        onStartDictation = { key, view -> controller.startInlineDictation(context, key, view) },
        onStopDictation = controller::stopInlineDictation,
        onCancelDictation = controller::cancelInlineDictation,
        onUpdateDraft = controller::updateDraft,
        onSendMessage = controller::sendMessage,
        onSendQuickPrompt = controller::sendQuickPrompt,
        onToggleToolGroup = controller::toggleToolGroupExpanded,
        photoActions = photoActions,
        starredActions = remember(controller) {
            StarredMessageActions(
                onToggleStar = controller::toggleMessageStar,
                onUnstarSnapshot = controller::unstarSnapshot,
                onRefreshList = controller::refreshStarredList,
                onRetryError = controller::retryStarredMutationOrRefresh,
                onOpenSnapshot = controller::openStarredSnapshot,
            )
        },
        onClearHighlightedMessage = controller::clearHighlightedMessage,
        onMarkPlanRead = controller::markPlanReviewed,
        onResolveInteraction = controller::resolveInteraction,
        onRetryItems = controller::retrySessionItems,
        onLoadChatImage = controller::loadChatImage,
        onToggleSessionReviewPicker = controller::toggleSessionReviewPicker,
        onRefreshSessionReview = controller::refreshSessionReview,
        onStartSessionReview = controller::startSessionReview,
        onCloseSessionReviewPicker = controller::closeSessionReviewPicker,
        onRefreshSessionFiles = controller::refreshSessionFiles,
        onToggleSessionFileDiff = controller::toggleSessionFileDiff,
        agentLifecycleActions = remember(controller) {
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
        },
    )
}

@Composable
private fun CockpitContextPane(
    state: SpatialUiState,
    controller: SpatialAppController,
    onOpenRemoteScreen: (Machine) -> Unit,
) {
    val palette = LocalSpatialPalette.current
    var workspaceExpanded by rememberSaveable { mutableStateOf(false) }
    Column(
        modifier = Modifier
            .fillMaxHeight()
            .width(280.dp)
            .padding(start = SpatialTokens.CardInset, top = SpatialTokens.CardInset, bottom = SpatialTokens.CardInset)
            .adaptiveGlassSurface(
                fill = palette.sidebarGlass,
                rim = palette.rimLight,
                radius = SpatialTokens.CardRadius,
            )
            .padding(SpatialTokens.GapCozy),
        verticalArrangement = Arrangement.spacedBy(SpatialTokens.GapCozy),
    ) {
        val context = LocalContext.current
        BrandStatusHeader(
            state = state,
            onCollapseSidebar = { controller.toggleSidebarCollapsed(context) },
        )

        val activeAssistantKey = state.activeAssistantSession?.key
        val actionableBySession = state.actionableCountBySession
        val actionableByMachine = state.actionableCountByMachine

        LazyColumn(
            modifier = Modifier.weight(1f).fillMaxWidth(),
            contentPadding = PaddingValues(vertical = 2.dp),
            verticalArrangement = Arrangement.spacedBy(10.dp),
        ) {
            if (state.primaryDestination == PrimaryDestination.Assistant) {
                val computerSessions = state.agentSessions
                if (computerSessions.isNotEmpty()) {
                    item(key = "computer-sessions") {
                        SidebarSectionHeader(stringResource(R.string.spacepro_computer_sessions))
                    }
                    items(computerSessions.take(3), key = { "agent-${it.key.path}" }) { session ->
                        ContextPaneRow(
                            label = session.displayTitle,
                            detail = listOfNotNull(
                                session.agentLabel.takeIf(String::isNotBlank),
                                state.machines.firstOrNull { it.id == session.machineId }?.displayName,
                            ).joinToString(" · "),
                            selected = false,
                            leading = { SessionMark(R.drawable.ic_lucide_terminal) },
                            onClick = {
                                controller.openAgentInSubwindow(session.key, SubwindowTab.Chat)
                            },
                        )
                    }
                    item(key = "all-sessions") {
                        ContextPaneRow(stringResource(R.string.spacepro_all_sessions), selected = false,
                            leading = { SpatialLeadingIcon(R.drawable.ic_lucide_messages_square, tint = PicoTheme.colorScheme.labelSecondary) },
                            trailing = { SpatialLeadingIcon(R.drawable.ic_spacepro_arrow_right) },
                            onClick = { controller.selectPrimaryDestination(PrimaryDestination.Agents) })
                    }
                }
                val sessions = state.assistantSessions
                if (sessions.isNotEmpty() || state.workspaceMode != WorkspaceMode.Unpaired) {
                    item(key = "assistant-header") {
                        Row(
                            modifier = Modifier.fillMaxWidth(),
                            verticalAlignment = Alignment.CenterVertically,
                            horizontalArrangement = Arrangement.SpaceBetween,
                        ) {
                            SidebarSectionHeader(text = stringResource(R.string.spacepro_recent_chats))
                            SpatialSecondaryIconButton(
                                onClick = controller::createNewAssistantChat,
                                enabled = !state.creatingAssistantChat,
                                modifier = Modifier.spatialCompactHitTarget(),
                            ) {
                                Icon(
                                    painter = painterResource(R.drawable.ic_spacepro_add),
                                    contentDescription = stringResource(
                                        if (state.creatingAssistantChat) R.string.spacepro_creating_chat else R.string.spacepro_new_chat,
                                    ),
                                    modifier = Modifier.size(20.dp),
                                )
                            }
                        }
                    }
                    items(sessions.take(6), key = { "asst-${it.key.path}" }) { session ->
                        val isMain = session.sessionId == state.mainAssistantSessionId
                        val title = if (isMain) stringResource(R.string.spacepro_main_chat) else session.displayTitle
                        val pendingCount = actionableBySession[session.key] ?: 0
                        val isSelected = !state.settingsOpen &&
                            state.activeWebDestination == null &&
                            activeAssistantKey == session.key
                        ContextPaneRow(
                            label = title,
                            selected = isSelected,
                            leading = { SessionMark(R.drawable.ic_lucide_message_circle) },
                            trailing = if (pendingCount > 0) {
                                { CountPill(count = pendingCount, accent = palette.needsYouText) }
                            } else null,
                            onClick = {
                                controller.openHubWebDestination(null)
                                controller.selectAssistantSession(session.key)
                            },
                        )
                    }
                }

                item(key = "workspace-section") {
                    ContextPaneRow(
                        label = stringResource(R.string.spacepro_section_workspace),
                        selected = false,
                        leading = { SpatialLeadingIcon(R.drawable.ic_spacepro_folder) },
                        trailing = {
                            val label = if (workspaceExpanded) R.string.spacepro_collapse else R.string.spacepro_expand
                            Text(stringResource(label), style = spatialMetaStyle(), color = PicoTheme.colorScheme.labelSecondary)
                        },
                        onClick = { workspaceExpanded = !workspaceExpanded },
                    )
                }

                if (workspaceExpanded) items(SpatialEntries.workbenches, key = { "ws-${it.name}" }) { dest ->
                    val badgeMeta = workspaceBadgeMeta(state, dest)
                    val isSelected = !state.settingsOpen && state.activeWebDestination == dest
                    ContextPaneRow(
                        label = stringResource(hubWebDestinationTitleRes(dest)),
                        selected = isSelected,
                        leading = {
                            Icon(
                                painter = painterResource(hubWebDestinationIconRes(dest)),
                                contentDescription = null,
                                modifier = Modifier.size(20.dp),
                                tint = if (isSelected) PicoTheme.colorScheme.labelPrimary else PicoTheme.colorScheme.labelSecondary,
                            )
                        },
                        trailing = badgeMeta?.let { meta ->
                            {
                                Text(
                                    text = meta,
                                    style = spatialMetaStyle(),
                                    color = PicoTheme.colorScheme.labelTertiary,
                                    maxLines = 1,
                                )
                            }
                        },
                        onClick = {
                            controller.closeSettings()
                            controller.openHubWebDestination(dest)
                        },
                    )
                }
            } else {
                item(key = "computers-header") {
                    SidebarSectionHeader(text = stringResource(R.string.spacepro_computers_heading))
                }
                item(key = "computers-all") {
                    ContextPaneRow(
                        label = stringResource(R.string.spacepro_all_computers),
                        selected = !state.settingsOpen && state.selectedMachineFilterId == null,
                        trailing = if (state.agentSessions.isNotEmpty()) {
                            {
                                Text(
                                    text = state.agentSessions.size.toString(),
                                    style = spatialMetaStyle(),
                                    color = PicoTheme.colorScheme.labelTertiary,
                                    maxLines = 1,
                                )
                            }
                        } else null,
                        onClick = { controller.selectMachineFilter(null) },
                    )
                }
                items(state.machines, key = { "machine-${it.id}" }) { machine ->
                    val machinePending = actionableByMachine[machine.id] ?: 0
                    ContextPaneRow(
                        label = machine.displayName,
                        selected = !state.settingsOpen && state.selectedMachineFilterId == machine.id,
                        leading = {
                            StatusDot(
                                color = if (machine.online) palette.unreadDot else PicoTheme.colorScheme.labelQuaternary,
                                size = 9.dp,
                            )
                        },
                        trailing = {
                            Row(
                                verticalAlignment = Alignment.CenterVertically,
                                horizontalArrangement = Arrangement.spacedBy(6.dp),
                            ) {
                                if (machinePending > 0) {
                                    CountPill(count = machinePending, accent = palette.needsYouText)
                                }
                                SpatialSecondaryIconButton(
                                    onClick = { onOpenRemoteScreen(machine) },
                                    modifier = Modifier.spatialCompactHitTarget(),
                                ) {
                                    Icon(
                                        painter = painterResource(R.drawable.ic_spacepro_screen),
                                        contentDescription = stringResource(R.string.spacepro_open_remote_screen),
                                        modifier = Modifier.size(20.dp),
                                    )
                                }
                            }
                        },
                        onClick = { controller.selectMachineFilter(machine.id) },
                    )
                }
            }
        }

        Divider(modifier = Modifier.fillMaxWidth())
        ContextPaneRow(
            label = stringResource(R.string.spacepro_nav_settings),
            selected = state.settingsOpen,
            leading = {
                Icon(
                    painter = painterResource(R.drawable.ic_spacepro_settings),
                    contentDescription = null,
                    modifier = Modifier.size(20.dp),
                    tint = if (state.settingsOpen) PicoTheme.colorScheme.labelPrimary else PicoTheme.colorScheme.labelSecondary,
                )
            },
            onClick = {
                controller.openHubWebDestination(null)
                controller.openSettings(SettingsSection.Connection)
            },
        )
    }
}

@Composable
private fun BrandStatusHeader(
    state: SpatialUiState,
    onCollapseSidebar: () -> Unit,
) {
    val palette = LocalSpatialPalette.current
    val (statusRes, dotColor, labelColor) = when (val mode = state.workspaceMode) {
        WorkspaceMode.Unpaired -> when {
            state.autoPairingInProgress -> Triple(R.string.spacepro_connecting_badge, palette.accent, PicoTheme.colorScheme.labelSecondary)
            state.localHubProbe.detected -> Triple(R.string.spacepro_local_hub_detected_title, palette.unreadDot, palette.positiveText)
            state.localHubProbe.probing -> Triple(R.string.spacepro_connecting_badge, palette.accent, PicoTheme.colorScheme.labelSecondary)
            else -> Triple(R.string.spacepro_offline_badge, PicoTheme.colorScheme.labelTertiary, PicoTheme.colorScheme.labelSecondary)
        }
        WorkspaceMode.Demo -> Triple(R.string.spacepro_demo_badge, palette.accent, PicoTheme.colorScheme.labelSecondary)
        is WorkspaceMode.Live -> {
            val presentation = mode.connectionState.spatialPresentation()
            Triple(
                presentation.badgeRes,
                presentation.tone.dotColor(palette, PicoTheme.colorScheme),
                presentation.tone.labelColor(palette, PicoTheme.colorScheme),
            )
        }
    }

    Row(
        modifier = Modifier.fillMaxWidth().padding(start = 8.dp, top = 2.dp, bottom = 2.dp),
        verticalAlignment = Alignment.CenterVertically,
    ) {
        Column(
            modifier = Modifier.weight(1f),
            verticalArrangement = Arrangement.spacedBy(4.dp),
        ) {
            Text(
                text = stringResource(R.string.spacepro_app_name),
                style = spatialTitleStyle(),
                color = PicoTheme.colorScheme.labelPrimary,
                maxLines = 1,
            )
            Row(
                verticalAlignment = Alignment.CenterVertically,
                horizontalArrangement = Arrangement.spacedBy(8.dp),
            ) {
                StatusDot(color = dotColor, size = 8.dp)
                Text(
                    text = stringResource(statusRes),
                    style = spatialMetaStyle(),
                    color = labelColor,
                    maxLines = 1,
                    overflow = TextOverflow.Ellipsis,
                )
            }
        }
        SpatialSecondaryIconButton(
            onClick = onCollapseSidebar,
            modifier = Modifier.spatialCompactHitTarget(),
        ) {
            Icon(
                painter = painterResource(R.drawable.ic_spacepro_back),
                contentDescription = stringResource(R.string.spacepro_sidebar_hide),
                modifier = Modifier.size(18.dp),
            )
        }
    }
}

@Composable
private fun SidebarSectionHeader(text: String) {
    Text(
        text = text,
        style = spatialMetaStyle(),
        color = PicoTheme.colorScheme.labelSecondary,
        modifier = Modifier.padding(horizontal = 10.dp, vertical = 2.dp),
        maxLines = 1,
    )
}

internal fun workspaceBadgeMeta(state: SpatialUiState, destination: HubWebDestination): String? = when (destination) {
    HubWebDestination.Inbox -> state.hubParity.openInboxCount.takeIf { it > 0 }?.toString()
    HubWebDestination.Todos -> state.hubParity.openTodosCount.takeIf { it > 0 }?.toString()
    HubWebDestination.TokenUsage -> state.hubParity.tokenUsage.todayTokens.takeIf { it > 0L }?.let(::formatCompactTokens)
    HubWebDestination.Machines -> state.machines.count { it.online }.takeIf { it > 0 }?.toString()
    HubWebDestination.Extensions -> state.hubParity.enabledExtensionsCount.takeIf { it > 0 }?.toString()
    HubWebDestination.Knowledge, HubWebDestination.Settings -> null
}

@Composable
internal fun CountPill(
    count: Int,
    accent: androidx.compose.ui.graphics.Color,
) {
    Box(
        modifier = Modifier
            .clip(RoundedCornerShape(SpatialTokens.PillRadius))
            .background(accent.copy(alpha = 0.22f))
            .padding(horizontal = 10.dp, vertical = 4.dp),
        contentAlignment = Alignment.Center,
    ) {
        Text(
            text = count.toString(),
            style = spatialMetaStyle(),
            color = accent,
            maxLines = 1,
        )
    }
}

@Composable
private fun ContextPaneRow(
    label: String,
    selected: Boolean,
    detail: String? = null,
    leading: (@Composable () -> Unit)? = null,
    trailing: (@Composable () -> Unit)? = null,
    onClick: () -> Unit,
) {
    val palette = LocalSpatialPalette.current
    Row(
        modifier = Modifier
            .fillMaxWidth()
            .defaultMinSize(minHeight = SpatialTokens.CompactHitMin)
            .clip(RoundedCornerShape(SpatialTokens.ControlRadius))
            .background(if (selected) palette.selectedSurface else Color.Transparent)
            .spatialControlFocus()
            .spatialHoverEffect()
            .clickable(role = Role.Button, onClick = onClick)
            .padding(horizontal = 14.dp, vertical = 10.dp),
        verticalAlignment = Alignment.CenterVertically,
        horizontalArrangement = Arrangement.spacedBy(12.dp),
    ) {
        leading?.invoke()
        Column(modifier = Modifier.weight(1f)) {
            Text(label, style = if (detail == null) spatialBodyStyle() else spatialSubtitleStyle(),
                color = PicoTheme.colorScheme.labelPrimary, maxLines = 1, overflow = TextOverflow.Ellipsis)
            if (detail != null) {
                Text(detail, style = spatialMetaStyle(), color = PicoTheme.colorScheme.labelSecondary,
                    maxLines = 1, overflow = TextOverflow.Ellipsis)
            }
        }
        trailing?.invoke()
    }
}

@Composable
private fun CockpitTitleBar(
    state: SpatialUiState,
    activeSlot: MainContentSlot,
    onCloseSettings: () -> Unit,
    onCloseWebDestination: () -> Unit,
    onExitDemo: () -> Unit,
    onOpenQuickSwitcher: () -> Unit,
    onOverview: () -> Unit,
    onToggleSidebar: () -> Unit,
) {
    val titleText = when (activeSlot) {
        MainContentSlot.Settings -> stringResource(R.string.spacepro_nav_settings)
        MainContentSlot.WebParity -> stringResource(
            hubWebDestinationTitleRes(state.activeWebDestination ?: HubWebDestination.Inbox),
        )
        MainContentSlot.Assistant -> {
            val active = state.activeAssistantSession
            if (active == null || active.sessionId == state.mainAssistantSessionId) {
                stringResource(R.string.spacepro_main_chat)
            } else {
                active.displayTitle
            }
        }
        MainContentSlot.Agents -> stringResource(R.string.spacepro_computer_sessions)
        MainContentSlot.Connect, MainContentSlot.Session -> return
    }

    TitleBar(
        title = {
            Text(
                text = titleText,
                style = spatialTitleStyle(),
                color = PicoTheme.colorScheme.labelPrimary,
                maxLines = 1,
            )
        },
        leadingActions = when (activeSlot) {
            MainContentSlot.Settings -> {
                {
                    SpatialSecondaryIconButton(onClick = onCloseSettings, modifier = Modifier.spatialIconTarget()) {
                        Icon(
                            painter = painterResource(R.drawable.ic_spacepro_close),
                            contentDescription = stringResource(R.string.spacepro_close),
                            modifier = Modifier.size(22.dp),
                        )
                    }
                }
            }
            MainContentSlot.WebParity -> {
                {
                    SpatialSecondaryIconButton(onClick = onCloseWebDestination, modifier = Modifier.spatialIconTarget()) {
                        Icon(
                            painter = painterResource(R.drawable.ic_spacepro_back),
                            contentDescription = stringResource(R.string.spacepro_web_back),
                            modifier = Modifier.size(22.dp),
                        )
                    }
                }
            }
            else -> if (state.sidebarCollapsed && state.workspaceMode != WorkspaceMode.Unpaired) {
                {
                    SpatialSecondaryIconButton(onClick = onToggleSidebar, modifier = Modifier.spatialIconTarget()) {
                        Icon(
                            painter = painterResource(R.drawable.ic_spacepro_arrow_right),
                            contentDescription = stringResource(R.string.spacepro_sidebar_show),
                            modifier = Modifier.size(22.dp),
                        )
                    }
                }
            } else null
        },
        trailingActions = {
            val palette = LocalSpatialPalette.current
            Row(
                verticalAlignment = Alignment.CenterVertically,
                horizontalArrangement = Arrangement.spacedBy(SpatialTokens.GapCozy),
            ) {
                if (state.workspaceMode != WorkspaceMode.Unpaired) {
                    Button(
                        onClick = onOpenQuickSwitcher,
                        size = ButtonDefaults.Regular,
                        modifier = Modifier.spatialCompactHitTarget(),
                        colors = ButtonDefaults.buttonColors(
                            containerColor = palette.controlFill,
                            contentColor = palette.primaryInk,
                        ),
                    ) {
                        Text(
                            text = stringResource(R.string.spacepro_quick_switcher_open),
                            style = spatialMetaStyle(),
                            maxLines = 1,
                        )
                    }
                }
                OverviewWindowButton(open = state.overviewWindowOpen, onClick = onOverview)
                if (state.workspaceMode == WorkspaceMode.Demo) {
                    Button(
                        onClick = onExitDemo,
                        size = ButtonDefaults.Regular,
                        modifier = Modifier.spatialCompactHitTarget(),
                        colors = ButtonDefaults.buttonColors(
                            containerColor = palette.controlFill,
                            contentColor = palette.primaryInk,
                        ),
                    ) {
                        Text(text = stringResource(R.string.spacepro_exit_demo), style = spatialMetaStyle(), maxLines = 1)
                    }
                }
            }
        },
    )
}

/**
 * Opens the Overview glance window, or, while it is open, brings it back in front of the user (#21529): PICO OS 6 has
 * no head-locked window, so a recall reopens it where the user is looking.
 */
@Composable
private fun OverviewWindowButton(open: Boolean, onClick: () -> Unit) {
    val palette = LocalSpatialPalette.current
    Button(
        onClick = onClick,
        size = ButtonDefaults.Regular,
        modifier = Modifier.spatialCompactHitTarget(),
        colors = ButtonDefaults.buttonColors(
            containerColor = palette.controlFill,
            contentColor = palette.primaryInk,
        ),
        leadingIcon = { SpatialLeadingIcon(R.drawable.ic_spacepro_usage, tint = palette.primaryInk) },
    ) {
        Text(
            text = stringResource(if (open) R.string.spacepro_overview_recall else R.string.spacepro_overview_open),
            style = spatialMetaStyle(),
            maxLines = 1,
        )
    }
}

@Composable
internal fun NoticeStrip(notice: String, onDismiss: () -> Unit) {
    val palette = LocalSpatialPalette.current
    Row(
        modifier = Modifier
            .fillMaxWidth()
            .padding(horizontal = 24.dp, vertical = 6.dp)
            .adaptiveGlassSurface(fill = palette.floatingGlass, rim = palette.rimLight)
            .padding(horizontal = 16.dp, vertical = 10.dp),
        verticalAlignment = Alignment.CenterVertically,
        horizontalArrangement = Arrangement.spacedBy(SpatialTokens.GapMin),
    ) {
        Text(
            text = notice,
            style = spatialBodyStyle(),
            color = PicoTheme.colorScheme.labelSecondary,
            modifier = Modifier.weight(1f),
            maxLines = 2,
        )
        SpatialSecondaryIconButton(onClick = onDismiss, modifier = Modifier.spatialIconTarget()) {
            Icon(
                painter = painterResource(R.drawable.ic_spacepro_close),
                contentDescription = stringResource(R.string.spacepro_close),
                modifier = Modifier.size(22.dp),
            )
        }
    }
}

/**
 * Canonical Persona visionOS / PICO OS 6 bottom "Needs You" floating glass ornament:
 * hidden completely when `waitingCount == 0`, styled in Persona's canonical Needs You Blue when active.
 */
@Composable
private fun VisionNeedsYouOrnament(
    modifier: Modifier,
    waitingCount: Int,
    followPoints: Set<ViewPoint>,
    onGo: () -> Unit,
) {
    val palette = LocalSpatialPalette.current
    var mounted by remember { mutableStateOf(waitingCount > 0) }
    var visible by remember { mutableStateOf(waitingCount > 0) }
    var displayedCount by remember { mutableStateOf(waitingCount.coerceAtLeast(1)) }

    LaunchedEffect(waitingCount) {
        if (waitingCount > 0) {
            displayedCount = waitingCount
            mounted = true
            visible = true
        } else if (mounted) {
            visible = false
            delay(200L)
            mounted = false
        }
    }

    if (!mounted) return

    val reduceMotion = LocalSpatialReduceMotion.current
    Toolbar(followViewpoints = followPoints) {
        AnimatedVisibility(
            modifier = modifier,
            visible = visible,
            enter = SpatialMotion.ornamentEnter(reduceMotion),
            exit = SpatialMotion.ornamentExit(reduceMotion),
        ) {
            Row(
                modifier = Modifier
                    .adaptiveGlassSurface(
                        fill = palette.floatingGlass,
                        rim = palette.rimLight,
                        radius = SpatialTokens.PillRadius,
                        elevation = 4.dp,
                    )
                    .padding(start = 18.dp, end = 8.dp, top = 6.dp, bottom = 6.dp),
                verticalAlignment = Alignment.CenterVertically,
                horizontalArrangement = Arrangement.spacedBy(14.dp),
            ) {
                Icon(
                    painter = painterResource(R.drawable.ic_spacepro_bell),
                    contentDescription = null,
                    modifier = Modifier.size(20.dp),
                    tint = palette.needsYouDot,
                )
                Text(
                    text = stringResource(R.string.spacepro_needs_you_summary),
                    style = spatialSubtitleStyle(),
                    color = PicoTheme.colorScheme.labelPrimary,
                    maxLines = 1,
                )
                CountPill(count = displayedCount, accent = palette.needsYouText)
                Spacer(modifier = Modifier.width(2.dp))
                Button(
                    onClick = onGo,
                    size = ButtonDefaults.Regular,
                    modifier = Modifier.spatialHitTarget(),
                    colors = ButtonDefaults.buttonColors(
                        containerColor = palette.needsYouDot,
                        contentColor = Color.White,
                    ),
                    trailingIcon = {
                        SpatialLeadingIcon(R.drawable.ic_spacepro_arrow_right, tint = Color.White)
                    },
                ) {
                    Text(
                        text = stringResource(R.string.spacepro_needs_you_go),
                        style = spatialBodyStyle(),
                        maxLines = 1,
                    )
                }
            }
        }
    }
}
