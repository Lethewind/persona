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
import androidx.compose.runtime.LaunchedEffect
import androidx.compose.runtime.collectAsState
import androidx.compose.runtime.getValue
import androidx.compose.runtime.mutableStateOf
import androidx.compose.runtime.remember
import androidx.compose.runtime.rememberUpdatedState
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
import persona.core.contracts.SessionKey
import persona.core.domain.sort.canSend
import persona.spacepro.R
import persona.spacepro.state.DetachedWindowBinding
import persona.spacepro.state.DetachedWindowShortcutAction
import persona.spacepro.state.SpatialAppController
import persona.spacepro.state.SpatialKeyboardShortcuts
import persona.spacepro.state.TerminalPanelRole
import persona.spacepro.state.WorkspaceMode
import persona.spacepro.state.toDetachedAgentWindowSlice

/**
 * Independent pop-out spatial WindowContainer (`persona_agent_window`) for a single live Agent:
 * pairs the agent conversation + approval deck on the left with its live VT terminal on the right,
 * with consistent WeChat/Persona inline dictation and 1-pinch Interrupt support.
 */
/** Pure attachment gate ensuring rejected preset companion containers stay inert while retaining shared-tag close protection. */
internal object DetachedWindowLaunchGate {
    fun isInteractive(
        hubMismatched: Boolean,
        focusExcluded: Boolean,
        bundleLayoutVersion: Long?,
        hasAttachTarget: Boolean,
        attachedWindowId: Long?,
    ): Boolean {
        if (hubMismatched || focusExcluded) return false
        if (bundleLayoutVersion != null && hasAttachTarget && attachedWindowId == null) return false
        return true
    }
}

@Composable
fun DetachedAgentWindow(
    controller: SpatialAppController,
    bundleMachineId: String?,
    bundleSessionId: String?,
    bundleHubGen: Long? = null,
    bundleFocusEpoch: Long? = null,
    bundleLayoutVersion: Long? = null,
    bundleLaunchToken: Long? = null,
    modifier: Modifier = Modifier,
) {
    // Resolved once per window: later pop-outs or selection changes must never retarget this window (#21529).
    val binding = remember(controller, bundleMachineId, bundleSessionId) {
        DetachedWindowBinding.resolve(bundleMachineId, bundleSessionId, controller.state.value.poppedAgentWindowKey)
    }
    val targetKey = binding.key
    val initialSlice = remember(controller, targetKey, bundleFocusEpoch) {
        controller.state.value.toDetachedAgentWindowSlice(targetKey, bundleFocusEpoch)
    }
    val sliceFlow = remember(controller, targetKey, bundleFocusEpoch) {
        controller.state.map { it.toDetachedAgentWindowSlice(targetKey, bundleFocusEpoch) }.distinctUntilChanged()
    }
    val slice by sliceFlow.collectAsState(initial = initialSlice)
    val state = remember(slice) { slice.toScopedUiState() }
    val palette = LocalSpatialPalette.current
    val context = LocalContext.current
    val hostView = LocalView.current
    // Bind this window to its originating hub generation (carried in the launch bundle, or the first
    // connected hub after cold start) so hub replacement never rebinds actions or sessions to another server.
    var boundHubGen by remember(controller, targetKey, bundleHubGen) {
        mutableStateOf(
            bundleHubGen?.takeIf { it > 0L }
                ?: if (initialSlice.workspaceMode != WorkspaceMode.Unpaired) initialSlice.hubGeneration else null,
        )
    }
    var boundFocusEpoch by remember(controller, targetKey, bundleHubGen, bundleFocusEpoch) {
        mutableStateOf(
            bundleFocusEpoch
                ?: if (initialSlice.workspaceMode != WorkspaceMode.Unpaired) initialSlice.detachedFocusEpoch else null,
        )
    }
    if (boundHubGen == null && slice.workspaceMode != WorkspaceMode.Unpaired) {
        boundHubGen = slice.hubGeneration
    } else if (boundHubGen != null &&
        slice.workspaceMode == WorkspaceMode.Demo &&
        boundHubGen != slice.hubGeneration &&
        boundHubGen in slice.demoSessionGens
    ) {
        // Rebind seamlessly across in-place Demo language refreshes without allowing cross-hub rebinding.
        boundHubGen = slice.hubGeneration
    }
    if (boundFocusEpoch == null && slice.workspaceMode != WorkspaceMode.Unpaired) {
        boundFocusEpoch = slice.detachedFocusEpoch
    }
    val hubMismatched = boundHubGen != null &&
        slice.workspaceMode != WorkspaceMode.Unpaired &&
        slice.hubGeneration != boundHubGen
    val focusExcluded = slice.focusExcluded ||
        (boundFocusEpoch != null && boundFocusEpoch!! < slice.detachedFocusEpoch)
    val activeAttachGen = boundHubGen?.takeIf {
        it == slice.hubGeneration && slice.workspaceMode != WorkspaceMode.Unpaired && !focusExcluded
    }
    val currentAttachGen by rememberUpdatedState(activeAttachGen)
    val photoActions = remember(controller, context) {
        PhotoComposerActions(
            onAttach = { key ->
                currentAttachGen?.let { gen ->
                    controller.attachPhoto(
                        context,
                        key,
                        expectedHubGen = gen,
                        expectedDictationOwner = persona.spacepro.state.SpatialDictationOwner.DetachedAgent,
                    )
                }
            },
            onRemove = { key, id ->
                currentAttachGen?.let { gen ->
                    controller.removePendingPhoto(
                        key,
                        id,
                        expectedHubGen = gen,
                        expectedDictationOwner = persona.spacepro.state.SpatialDictationOwner.DetachedAgent,
                    )
                }
            },
            onRetry = { key, id ->
                currentAttachGen?.let { gen ->
                    controller.retryPendingPhoto(
                        context,
                        key,
                        id,
                        expectedHubGen = gen,
                        expectedDictationOwner = persona.spacepro.state.SpatialDictationOwner.DetachedAgent,
                    )
                }
            },
        )
    }
    val starredActions = remember(controller) {
        StarredMessageActions(
            onToggleStar = { session, row, speaker ->
                currentAttachGen?.let { gen -> controller.toggleMessageStar(session, row, speaker, expectedHubGen = gen) }
            },
            onUnstarSnapshot = { snapshot ->
                currentAttachGen?.let { gen -> controller.unstarSnapshot(snapshot, expectedHubGen = gen) }
            },
            onRefreshList = {
                currentAttachGen?.let { gen -> controller.refreshStarredList(expectedHubGen = gen) }
            },
            onRetryError = {
                currentAttachGen?.let { gen -> controller.retryStarredMutationOrRefresh(expectedHubGen = gen) }
            },
            onOpenSnapshot = { snapshot ->
                currentAttachGen?.let { gen -> controller.openStarredSnapshot(snapshot, expectedHubGen = gen) }
            },
        )
    }
    val swarmBoardActions = remember(controller) {
        SwarmBoardActions(
            onProbeSummary = { session, hubGen ->
                controller.probeSwarmSummary(session, expectedHubGen = hubGen)
            },
            onOpenBoard = { session, hubGen ->
                controller.openSwarmBoard(session, expectedHubGen = hubGen)
            },
            onCloseBoard = controller::closeSwarmBoard,
            onRefreshBoard = controller::refreshSwarmBoard,
            onSelectMemberFilter = controller::selectSwarmMemberFilter,
            onSelectThreadFilter = controller::selectSwarmThreadFilter,
            onToggleOnlyNew = controller::toggleSwarmOnlyNew,
            onToggleGoalExpanded = controller::toggleSwarmGoalExpanded,
            onOpenMemberSession = { member, openGen ->
                val _ = controller.openSwarmMemberSession(member, expectedOpenGeneration = openGen)
            },
            onVisibilityChanged = controller::reconcileSwarmBoardVisibility,
        )
    }
    var attachedWindowId by remember(targetKey, activeAttachGen, boundFocusEpoch, bundleLayoutVersion, bundleLaunchToken, focusExcluded) {
        mutableStateOf<Long?>(null)
    }
    val windowInteractive = DetachedWindowLaunchGate.isInteractive(
        hubMismatched = hubMismatched,
        focusExcluded = focusExcluded,
        bundleLayoutVersion = bundleLayoutVersion,
        hasAttachTarget = targetKey != null && activeAttachGen != null,
        attachedWindowId = attachedWindowId,
    )
    val session = if (windowInteractive) slice.session else null
    val computer = if (windowInteractive) slice.computer else null
    var terminalFocused by remember(targetKey, boundHubGen) { mutableStateOf(false) }
    var lifecycleTrayOpen by remember(targetKey, boundHubGen) { mutableStateOf(false) }
    var modesTrayOpen by remember(targetKey, boundHubGen) { mutableStateOf(false) }
    val modeActions = remember(controller) {
        AgentModeActions(
            onPrepare = controller::prepareAgentModes,
            onSetPermissionMode = { key, mode ->
                currentAttachGen?.let { gen -> controller.setAgentPermissionMode(key, mode, expectedHubGen = gen) }
            },
            onSetModelAndEffort = { key, modelId, effort ->
                currentAttachGen?.let { gen -> controller.setAgentModelAndEffort(key, modelId, effort, expectedHubGen = gen) }
            },
            onSetEffortOnly = { key, effort ->
                currentAttachGen?.let { gen -> controller.setAgentEffortOnly(key, effort, expectedHubGen = gen) }
            },
            onSetSpeedTier = { key, speedId ->
                currentAttachGen?.let { gen -> controller.setAgentSpeedTier(key, speedId, expectedHubGen = gen) }
            },
            onSetUltracode = { key, enabled ->
                currentAttachGen?.let { gen -> controller.setAgentUltracode(key, enabled, expectedHubGen = gen) }
            },
            onDismissUltracodeLost = { key ->
                currentAttachGen?.let { gen -> controller.dismissAgentUltracodeLost(key, expectedHubGen = gen) }
            },
            onAttachSession = { key ->
                currentAttachGen?.let { gen -> controller.attachAgentSession(key, expectedHubGen = gen) }
            },
            onVerifyUncertain = controller::verifyUncertainAgentMode,
            onDismissError = controller::dismissAgentModeError,
        )
    }
    val lifecycleActions = remember(controller) {
        AgentLifecycleActions(
            onTogglePin = { key ->
                currentAttachGen?.let { gen -> controller.toggleAgentPin(key, expectedHubGen = gen) }
            },
            onToggleMute = { key ->
                currentAttachGen?.let { gen -> controller.toggleAgentMute(key, expectedHubGen = gen) }
            },
            onRename = { key, title ->
                currentAttachGen?.let { gen -> controller.renameAgentSession(key, title, expectedHubGen = gen) }
            },
            onFork = { key ->
                currentAttachGen?.let { gen -> controller.forkAgentSession(key, expectedHubGen = gen) }
            },
            onArchive = { key ->
                currentAttachGen?.let { gen -> controller.archiveAgentSession(key, expectedHubGen = gen) }
            },
            onCloseSession = { key ->
                currentAttachGen?.let { gen -> controller.closeAgentSession(key, expectedHubGen = gen) }
            },
            onDeleteSession = { key ->
                currentAttachGen?.let { gen -> controller.deleteAgentSession(key, expectedHubGen = gen) }
            },
            onRefreshArchived = { controller.refreshArchivedAgentSessions() },
            onRestoreArchived = controller::restoreArchivedAgentSession,
            onRefreshSnapshot = controller::verifyUncertainAgentSession,
            onDismissError = controller::dismissAgentLifecycleError,
        )
    }

    val writableDetachedSessionKey = session?.takeIf { it.canSend }?.key
    val activeShortcutCapture = remember { mutableStateOf<Triple<SessionKey, Long, Long>?>(null) }
    DisposableEffect(writableDetachedSessionKey, activeAttachGen) {
        onDispose {
            val captured = activeShortcutCapture.value
            if (captured != null && captured.first == writableDetachedSessionKey && captured.second == activeAttachGen) {
                activeShortcutCapture.value = null
                controller.stopInlineDictation(
                    sendNow = false,
                    expectedSessionKey = captured.first,
                    expectedHubGen = captured.second,
                    expectedCaptureToken = captured.third,
                    expectedOwner = persona.spacepro.state.SpatialDictationOwner.DetachedAgent,
                )
            }
        }
    }

    LaunchedEffect(focusExcluded, targetKey, boundFocusEpoch) {
        if (focusExcluded && targetKey != null) {
            controller.closeExcludedDetachedAgentWindowIfStale(
                context = context,
                sessionKey = targetKey,
                excludedFocusEpoch = boundFocusEpoch,
            )
        }
    }

    val lastAttachedRef = remember(controller, targetKey, bundleLayoutVersion, bundleLaunchToken) {
        mutableStateOf<Pair<Long, Long>?>(null)
    }

    DisposableEffect(controller, targetKey, bundleLayoutVersion, bundleLaunchToken) {
        onDispose {
            val last = lastAttachedRef.value
            if (targetKey != null && last != null) {
                controller.detachAgentWindow(
                    sessionKey = targetKey,
                    expectedHubGen = last.first,
                    attachmentId = last.second,
                    finalContainerDispose = true,
                )
            } else if (targetKey != null && bundleLaunchToken != null) {
                controller.retireUnattachedAgentLaunch(
                    sessionKey = targetKey,
                    launchToken = bundleLaunchToken,
                )
            }
        }
    }

    DisposableEffect(targetKey, activeAttachGen, boundFocusEpoch, bundleLayoutVersion, bundleLaunchToken, focusExcluded) {
        val attachedId = if (targetKey != null && activeAttachGen != null && !focusExcluded) {
            controller.attachDetachedAgentWindow(
                sessionKey = targetKey,
                expectedHubGen = activeAttachGen,
                launchFocusEpoch = boundFocusEpoch,
                launchLayoutVersion = bundleLayoutVersion,
                launchToken = bundleLaunchToken,
            )
        } else {
            null
        }
        attachedWindowId = attachedId
        if (attachedId != null && activeAttachGen != null) {
            lastAttachedRef.value = activeAttachGen to attachedId
        }
        if (attachedId == null && targetKey != null && activeAttachGen != null && bundleLayoutVersion != null && !focusExcluded) {
            controller.closeRevokedDetachedAgentWindowIfStale(context, targetKey)
        }
        onDispose {
            attachedWindowId = null
            if (targetKey != null && activeAttachGen != null && attachedId != null) {
                controller.detachAgentWindow(
                    sessionKey = targetKey,
                    expectedHubGen = activeAttachGen,
                    attachmentId = attachedId,
                )
            }
        }
    }

    Column(
        modifier = modifier
            .fillMaxSize()
            .adaptiveGlassSurface(fill = palette.windowGlass, rim = palette.rimLight, radius = SpatialTokens.WindowRadius)
            .onPreviewKeyEvent { event ->
                if (event.type != KeyEventType.KeyDown || targetKey == null || hubMismatched || focusExcluded || session == null) return@onPreviewKeyEvent false
                val native = event.nativeKeyEvent
                val ownsDetachedDictation = slice.activeDictationForSession &&
                    slice.activeDictationOwner == persona.spacepro.state.SpatialDictationOwner.DetachedAgent
                val canDismiss = ownsDetachedDictation ||
                    slice.sessionReview?.pickerOpen == true ||
                    lifecycleTrayOpen ||
                    modesTrayOpen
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
                        if (ownsDetachedDictation) {
                            activeAttachGen?.let { gen ->
                                controller.cancelInlineDictation(
                                    expectedSessionKey = targetKey,
                                    expectedHubGen = gen,
                                    expectedCaptureToken = slice.voiceStateForSession?.captureToken?.takeIf { it > 0L },
                                    expectedOwner = persona.spacepro.state.SpatialDictationOwner.DetachedAgent,
                                )
                            }
                        } else if (modesTrayOpen) {
                            modesTrayOpen = false
                        } else if (lifecycleTrayOpen) {
                            lifecycleTrayOpen = false
                        } else if (slice.sessionReview?.pickerOpen == true) {
                            activeAttachGen?.let { gen ->
                                controller.closeSessionReviewPicker(targetKey, expectedHubGen = gen)
                            }
                        }
                    }
                    DetachedWindowShortcutAction.ToggleDictation -> {
                        if (ownsDetachedDictation) {
                            activeShortcutCapture.value = null
                            activeAttachGen?.let { gen ->
                                controller.stopInlineDictation(
                                    sendNow = false,
                                    expectedSessionKey = targetKey,
                                    expectedHubGen = gen,
                                    expectedCaptureToken = slice.voiceStateForSession?.captureToken?.takeIf { it > 0L },
                                    expectedOwner = persona.spacepro.state.SpatialDictationOwner.DetachedAgent,
                                )
                            }
                        } else if (!slice.anyInlineDictationActive && writableDetachedSessionKey != null && activeAttachGen != null) {
                            val tok = controller.startInlineDictation(
                                context,
                                writableDetachedSessionKey,
                                hostView,
                                expectedHubGen = activeAttachGen,
                                owner = persona.spacepro.state.SpatialDictationOwner.DetachedAgent,
                            )
                            if (tok > 0L) {
                                activeShortcutCapture.value = Triple(writableDetachedSessionKey, activeAttachGen, tok)
                            }
                        }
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
                                onClick = {
                                    activeAttachGen?.let { gen ->
                                        controller.openRemoteScreenWindow(context, machine, expectedHubGen = gen)
                                    }
                                },
                                modifier = Modifier.spatialCompactHitTarget(),
                            ) {
                                Icon(
                                    painter = painterResource(R.drawable.ic_spacepro_screen),
                                    contentDescription = stringResource(R.string.spacepro_open_remote_screen),
                                    modifier = Modifier.size(20.dp),
                                )
                            }
                        }
                        SpatialAgentModesHeaderAction(
                            session = s,
                            state = state,
                            expanded = modesTrayOpen,
                            onToggleExpanded = {
                                modesTrayOpen = !modesTrayOpen
                                if (modesTrayOpen) lifecycleTrayOpen = false
                            },
                        )
                        SpatialAgentLifecycleHeaderAction(
                            session = s,
                            expanded = lifecycleTrayOpen,
                            onToggleExpanded = {
                                lifecycleTrayOpen = !lifecycleTrayOpen
                                if (lifecycleTrayOpen) modesTrayOpen = false
                            },
                        )
                        SpatialSessionReviewHeaderAction(
                            toolbar = AgentToolbar.Detached,
                            state = state,
                            session = s,
                            onTogglePicker = {
                                activeAttachGen?.let { gen ->
                                    controller.toggleSessionReviewPicker(s.key, expectedHubGen = gen)
                                }
                            },
                        )
                        if (s.foldedState == AgentState.Working) {
                            Button(
                                onClick = {
                                    activeAttachGen?.let { gen ->
                                        controller.interruptSession(s.key, expectedHubGen = gen)
                                    }
                                },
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

        val pendingForSession = slice.pendingForSession
        SpatialAgentModesTray(
            expanded = modesTrayOpen,
            state = state,
            session = session,
            actions = modeActions,
        )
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
            onRefresh = {
                activeAttachGen?.let { gen -> controller.refreshSessionReview(session.key, expectedHubGen = gen) }
            },
            onStartReview = { req ->
                activeAttachGen?.let { gen -> controller.startSessionReview(session.key, req, expectedHubGen = gen) }
            },
            onClose = {
                activeAttachGen?.let { gen -> controller.closeSessionReviewPicker(session.key, expectedHubGen = gen) }
            },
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
                            onMarkPlanRead = { id ->
                                activeAttachGen?.let { gen ->
                                    controller.markPlanReviewed(id, expectedHubGen = gen)
                                }
                            },
                            onResolve = { interaction, action, draft ->
                                activeAttachGen?.let { gen ->
                                    controller.resolveInteraction(interaction, action, draft, expectedHubGen = gen)
                                }
                            },
                            onQuickReply = { key, prompt ->
                                activeAttachGen?.let { gen ->
                                    controller.sendQuickPrompt(key, prompt, expectedHubGen = gen)
                                }
                            },
                        )
                    }
                    Divider(modifier = Modifier.fillMaxWidth())
                }
                Box(modifier = Modifier.weight(1f).fillMaxWidth()) {
                    ConversationPane(
                        session = session,
                        state = state,
                        dictationOwner = persona.spacepro.state.SpatialDictationOwner.DetachedAgent,
                        voiceMeterFlow = controller.voiceMeter,
                        composerPlaceholder = stringResource(R.string.spacepro_agent_composer_placeholder),
                        onStartDictation = { view ->
                            activeAttachGen?.let { gen ->
                                controller.startInlineDictation(
                                    context,
                                    session.key,
                                    view,
                                    expectedHubGen = gen,
                                    owner = persona.spacepro.state.SpatialDictationOwner.DetachedAgent,
                                )
                            } ?: 0L
                        },
                        onStopDictation = { sendNow, explicitToken ->
                            activeAttachGen?.let { gen ->
                                controller.stopInlineDictation(
                                    sendNow = sendNow,
                                    expectedSessionKey = session.key,
                                    expectedHubGen = gen,
                                    expectedCaptureToken = explicitToken ?: slice.voiceStateForSession?.captureToken?.takeIf { it > 0L },
                                    expectedOwner = persona.spacepro.state.SpatialDictationOwner.DetachedAgent,
                                )
                            }
                        },
                        onCancelDictation = { explicitToken ->
                            activeAttachGen?.let { gen ->
                                controller.cancelInlineDictation(
                                    expectedSessionKey = session.key,
                                    expectedHubGen = gen,
                                    expectedCaptureToken = explicitToken ?: slice.voiceStateForSession?.captureToken?.takeIf { it > 0L },
                                    expectedOwner = persona.spacepro.state.SpatialDictationOwner.DetachedAgent,
                                )
                            }
                        },
                        onUpdateDraft = { key, draft ->
                            activeAttachGen?.let { gen -> controller.updateDraft(key, draft, expectedHubGen = gen) }
                        },
                        onSendMessage = { key, text, allowedPhotoIds, composerGen ->
                            activeAttachGen?.let { gen ->
                                controller.sendMessage(
                                    sessionKey = key,
                                    rawText = text,
                                    expectedHubGen = gen,
                                    expectedDictationOwner = persona.spacepro.state.SpatialDictationOwner.DetachedAgent,
                                    allowedPhotoIds = allowedPhotoIds,
                                    expectedComposerGen = composerGen,
                                )
                            }
                        },
                        onSendQuickPrompt = { key, prompt ->
                            activeAttachGen?.let { gen ->
                                controller.sendQuickPrompt(key, prompt, expectedHubGen = gen)
                            }
                        },
                        onToggleToolGroup = controller::toggleToolGroupExpanded,
                        onRetryItems = { key ->
                            activeAttachGen?.let { gen -> controller.retrySessionItems(key, expectedHubGen = gen) }
                        },
                        transcriptPagingActions = remember(controller, activeAttachGen) {
                            TranscriptPagingActions(
                                onLoadOlder = { key ->
                                    activeAttachGen?.let { gen -> controller.loadOlderSessionItems(key, expectedHubGen = gen) }
                                },
                                onExpandFullItem = { key, itemId ->
                                    activeAttachGen?.let { gen -> controller.expandFullItem(key, itemId, expectedHubGen = gen) }
                                },
                            )
                        },
                        onLoadChatImage = { key, itemId ->
                            activeAttachGen?.let { gen -> controller.loadChatImage(key, itemId, expectedHubGen = gen) }
                        },
                        photoActions = photoActions,
                        starredActions = starredActions,
                        swarmBoardActions = swarmBoardActions,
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
                val terminalFlow = remember(controller, session.key) {
                    controller.terminalSnapshotFlow(session.key)
                }
                val initialTerminal = remember(controller, session.key) {
                    controller.state.value.terminalSnapshots[session.key]
                }
                LiveTerminalPanel(
                    sessionKey = session.key,
                    role = TerminalPanelRole.Detached,
                    state = state,
                    terminalSnapshotFlow = terminalFlow,
                    initialTerminalSnapshot = initialTerminal,
                    onSendTerminalKeys = { key, keys, text ->
                        activeAttachGen?.let { gen ->
                            controller.sendTerminalKeys(key, keys, text, expectedHubGen = gen)
                        } ?: false
                    },
                    onTerminalViewport = { key, role, size ->
                        activeAttachGen?.let { gen ->
                            controller.setTerminalViewport(key, role, size, expectedHubGen = gen)
                        }
                    },
                    onTerminalPanelGone = { key, role ->
                        boundHubGen?.let { gen ->
                            controller.releaseTerminalViewport(key, role, expectedHubGen = gen)
                        }
                    },
                    onTakeOverTerminal = { key ->
                        activeAttachGen?.let { gen ->
                            val _ = controller.takeOverTerminal(key, expectedHubGen = gen)
                        }
                    },
                )
            }
        }
    }
}
