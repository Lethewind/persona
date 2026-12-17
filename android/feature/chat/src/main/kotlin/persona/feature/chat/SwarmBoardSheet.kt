package persona.feature.chat

import android.content.res.Resources
import androidx.compose.animation.core.FastOutSlowInEasing
import androidx.compose.animation.core.RepeatMode
import androidx.compose.animation.core.animateFloat
import androidx.compose.animation.core.infiniteRepeatable
import androidx.compose.animation.core.rememberInfiniteTransition
import androidx.compose.animation.core.tween
import androidx.compose.foundation.background
import androidx.compose.foundation.border
import androidx.compose.foundation.clickable
import androidx.compose.foundation.layout.Arrangement
import androidx.compose.foundation.layout.Box
import androidx.compose.foundation.layout.Column
import androidx.compose.foundation.layout.ExperimentalLayoutApi
import androidx.compose.foundation.layout.FlowRow
import androidx.compose.foundation.layout.PaddingValues
import androidx.compose.foundation.layout.Row
import androidx.compose.foundation.layout.Spacer
import androidx.compose.foundation.layout.fillMaxWidth
import androidx.compose.foundation.layout.height
import androidx.compose.foundation.layout.heightIn
import androidx.compose.foundation.layout.padding
import androidx.compose.foundation.layout.size
import androidx.compose.foundation.layout.widthIn
import androidx.compose.foundation.lazy.LazyColumn
import androidx.compose.foundation.lazy.LazyListScope
import androidx.compose.foundation.lazy.LazyListState
import androidx.compose.foundation.lazy.LazyRow
import androidx.compose.foundation.lazy.items
import androidx.compose.foundation.lazy.rememberLazyListState
import androidx.compose.foundation.shape.CircleShape
import androidx.compose.foundation.shape.RoundedCornerShape
import androidx.compose.material3.Text
import androidx.compose.runtime.Composable
import androidx.compose.runtime.LaunchedEffect
import androidx.compose.runtime.State
import androidx.compose.runtime.getValue
import androidx.compose.runtime.mutableIntStateOf
import androidx.compose.runtime.mutableLongStateOf
import androidx.compose.runtime.mutableStateMapOf
import androidx.compose.runtime.mutableStateOf
import androidx.compose.runtime.remember
import androidx.compose.runtime.rememberCoroutineScope
import androidx.compose.runtime.setValue
import androidx.compose.runtime.snapshotFlow
import androidx.compose.ui.Alignment
import androidx.compose.ui.Modifier
import androidx.compose.ui.draw.clip
import androidx.compose.ui.draw.drawWithContent
import androidx.compose.ui.draw.shadow
import androidx.compose.ui.geometry.Offset
import androidx.compose.ui.geometry.Size
import androidx.compose.ui.graphics.Brush
import androidx.compose.ui.graphics.Color
import androidx.compose.ui.graphics.compositeOver
import androidx.compose.ui.graphics.graphicsLayer
import androidx.compose.ui.platform.LocalResources
import androidx.compose.ui.platform.testTag
import androidx.compose.ui.res.pluralStringResource
import androidx.compose.ui.res.stringResource
import androidx.compose.ui.semantics.Role
import androidx.compose.ui.semantics.clearAndSetSemantics
import androidx.compose.ui.semantics.semantics
import androidx.compose.ui.semantics.stateDescription
import androidx.compose.ui.semantics.testTag
import androidx.compose.ui.text.font.FontFamily
import androidx.compose.ui.text.font.FontWeight
import androidx.compose.ui.text.style.TextOverflow
import androidx.compose.ui.unit.Dp
import androidx.lifecycle.Lifecycle
import androidx.lifecycle.compose.LocalLifecycleOwner
import androidx.lifecycle.compose.collectAsStateWithLifecycle
import androidx.lifecycle.compose.currentStateAsState
import java.time.LocalDate
import kotlinx.coroutines.CancellationException
import kotlinx.coroutines.delay
import kotlinx.coroutines.flow.distinctUntilChanged
import kotlinx.coroutines.flow.first
import kotlinx.coroutines.launch
import persona.core.contracts.SessionKey
import persona.core.contracts.SwarmMember
import persona.core.contracts.SwarmMessage
import persona.core.contracts.SwarmPlan
import persona.core.contracts.SwarmSummary
import persona.core.contracts.SwarmThread
import persona.core.contracts.SwarmWorker
import persona.core.contracts.api.SwarmBoardApi
import persona.core.designsystem.GroupPosition
import persona.core.designsystem.JButton
import persona.core.designsystem.JButtonKind
import persona.core.designsystem.JButtonSize
import persona.core.designsystem.JChip
import persona.core.designsystem.JEmptyState
import persona.core.designsystem.JGroupItem
import persona.core.designsystem.JIcon
import persona.core.designsystem.JIconButton
import persona.core.designsystem.JLoading
import persona.core.designsystem.JNotice
import persona.core.designsystem.JRow
import persona.core.designsystem.JSectionHeader
import persona.core.designsystem.JSheet
import persona.core.designsystem.JSpinner
import persona.core.designsystem.JStatusDot
import persona.core.designsystem.JTag
import persona.core.designsystem.LocalIconsRaised
import persona.core.designsystem.PersonaTheme
import persona.core.designsystem.Status
import persona.core.designsystem.Tokens
import persona.core.designsystem.Tone
import persona.core.designsystem.icons.PersonaIcons
import persona.core.designsystem.rowPadding

/**
 * Lightweight probe for whether a conversation or coding session has an attached Swarm.
 * Emits [SwarmProbeState.Hidden] while loading, offline, or when no Swarm exists (zero presence).
 * When the lifecycle is at least [Lifecycle.State.STARTED] and not [paused], re-probes periodically
 * while the Swarm is active or while the conversation is actively working so mid-chat Swarm starts
 * and completions keep the top-bar status dot up to date without polling idle conversations.
 */
@Composable
fun rememberSwarmProbe(
    target: SwarmBoardTarget?,
    api: SwarmBoardApi?,
    online: Boolean = true,
    working: Boolean = false,
    paused: Boolean = false,
    refreshKey: Any? = null,
    activePollMillis: Long = SWARM_PROBE_ACTIVE_POLL_MS,
    workingPollMillis: Long = SWARM_PROBE_WORKING_POLL_MS,
): State<SwarmProbeState> {
    val state = remember(target, api) { mutableStateOf<SwarmProbeState>(SwarmProbeState.Hidden) }
    var unsupported by remember(target, api) { mutableStateOf(false) }
    val lifecycleState by LocalLifecycleOwner.current.lifecycle.currentStateAsState()

    LaunchedEffect(target, api, online, working, paused, refreshKey, lifecycleState, activePollMillis, workingPollMillis) {
        if (target == null || api == null) {
            state.value = SwarmProbeState.Hidden
            return@LaunchedEffect
        }
        if (!online || paused || unsupported || !lifecycleState.isAtLeast(Lifecycle.State.STARTED)) {
            return@LaunchedEffect
        }
        while (true) {
            when (val outcome = probeSwarmSummaryOutcome(target, api)) {
                SwarmProbeOutcome.Unsupported -> {
                    unsupported = true
                    state.value = SwarmProbeState.Hidden
                    break
                }
                is SwarmProbeOutcome.Loaded -> {
                    state.value = outcome.state
                }
                SwarmProbeOutcome.Failed -> {
                    // Preserve any already-known presence across transient network hiccups.
                }
            }
            val nextDelay = when (val current = state.value) {
                is SwarmProbeState.Present -> if (current.summary.active) activePollMillis else null
                SwarmProbeState.Hidden -> if (working) workingPollMillis else null
            } ?: break
            delay(nextDelay)
        }
    }
    return state
}

/** Maps a wire Swarm member state (`working` / `waiting` / `stopped` / `unknown`) to a design-system [Status]. */
internal fun swarmMemberStatus(state: String): Status = when (state) {
    "working" -> Status.Working
    "waiting" -> Status.Waiting
    "stopped" -> Status.Idle
    else -> Status.Unknown
}

/** Localized display label for a wire Swarm member state. */
internal fun swarmMemberStateLabel(res: Resources, state: String): String = when (state) {
    "working" -> res.getString(R.string.chat_swarm_member_state_working)
    "waiting" -> res.getString(R.string.chat_swarm_member_state_waiting)
    "stopped" -> res.getString(R.string.chat_swarm_member_state_stopped)
    else -> res.getString(R.string.chat_swarm_member_state_unknown)
}

/** Localized summary status word (`Running` / `Waiting` / `Ended`) for a [SwarmSummary]. */
internal fun swarmSummaryStatusLabel(res: Resources, summary: SwarmSummary): String = when {
    summary.workingCount > 0 -> res.getString(R.string.chat_swarm_status_active)
    summary.active || summary.waitingCount > 0 -> res.getString(R.string.chat_swarm_status_waiting)
    else -> res.getString(R.string.chat_swarm_status_ended)
}

internal fun swarmTopBarStateKey(summary: SwarmSummary): String = when {
    summary.workingCount > 0 -> "working"
    summary.active || summary.waitingCount > 0 -> "waiting"
    else -> "ended"
}

/** Safe horizontal padding inside bordered/filled Swarm cards across all styles (including `AppStyle.Brief` where `rowPadding == 0.dp`). */
private val swarmCardHorizontalPadding: Dp
    @Composable get() = maxOf(rowPadding, Tokens.Space.m)

/**
 * Native top-bar Swarm entry icon button shared by Coding Agent (`ChatHeader`) and Persona Assistant
 * (`AssistantTopBar`). Adapts automatically to `LocalIconsRaised` and all 6 theme variants (`Glass` /
 * `Brief` / `Board` × Light / Dark). Renders zero nodes when [summary] is absent.
 */
@Composable
fun SwarmTopBarButton(
    summary: SwarmSummary,
    onClick: () -> Unit,
    modifier: Modifier = Modifier,
    selected: Boolean = false,
) {
    if (!summary.present) return
    val palette = PersonaTheme.palette
    val raised = LocalIconsRaised.current
    val res = LocalResources.current
    val baseTitle = summary.title?.trim()?.takeIf(String::isNotEmpty)
        ?: stringResource(R.string.chat_swarm_entry_title)
    val statusText = swarmSummaryStatusLabel(res, summary)
    val contentDesc = if (summary.workerCount > 0) {
        val workersLabel = pluralStringResource(R.plurals.chat_swarm_entry_workers_count, summary.workerCount, summary.workerCount)
        stringResource(R.string.chat_swarm_topbar_a11y_with_workers, baseTitle, workersLabel, statusText)
    } else {
        stringResource(R.string.chat_swarm_topbar_a11y_no_workers, baseTitle, statusText)
    }
    val cutoutColor = if (raised) palette.surfaceOpaque else palette.background

    Box(modifier = modifier, contentAlignment = Alignment.Center) {
        // Never pass `badge = true`: that slot is reserved for blue NeedsYou approvals.
        JIconButton(
            icon = PersonaIcons.groupChat,
            contentDescription = contentDesc,
            onClick = onClick,
            modifier = Modifier
                .semantics { stateDescription = statusText }
                .testTag("swarm-topbar-button"),
            tint = if (summary.active) palette.ink else palette.ink2,
            badge = false,
            selected = selected,
            count = summary.workerCount,
        )
        SwarmTopBarStatusDot(
            summary = summary,
            cutoutColor = cutoutColor,
            modifier = Modifier
                .align(Alignment.TopEnd)
                .padding(top = Tokens.Space.s, end = Tokens.Space.s),
        )
    }
}

@Composable
private fun SwarmTopBarStatusDot(
    summary: SwarmSummary,
    cutoutColor: Color,
    modifier: Modifier = Modifier,
) {
    val stateKey = swarmTopBarStateKey(summary)
    val working = stateKey == "working"
    val reduceMotion = PersonaTheme.reduceMotion
    val breathAlpha = if (working && !reduceMotion) {
        rememberInfiniteTransition(label = "swarm-topbar-dot").animateFloat(
            initialValue = 1f,
            targetValue = 0.45f,
            animationSpec = infiniteRepeatable(
                animation = tween(durationMillis = Tokens.Motion.NeedsYouBreath.duration, easing = FastOutSlowInEasing),
                repeatMode = RepeatMode.Reverse,
            ),
            label = "swarm-topbar-dot-alpha",
        )
    } else {
        null
    }
    val dotStatus = when (stateKey) {
        "working" -> Status.Working
        "waiting" -> Status.Waiting
        else -> Status.Idle
    }
    val dotSize = if (stateKey == "ended") Tokens.Space.Standard.sm else Tokens.Size.dotS

    Box(
        modifier = modifier
            .clearAndSetSemantics { testTag = "swarm-topbar-dot:$stateKey" }
            .clip(CircleShape)
            .background(cutoutColor)
            .padding(Tokens.Size.lineMedium),
        contentAlignment = Alignment.Center,
    ) {
        JStatusDot(
            status = dotStatus,
            size = dotSize,
            breathes = false,
            modifier = Modifier.graphicsLayer {
                alpha = when {
                    breathAlpha != null -> breathAlpha.value
                    stateKey == "ended" -> 0.65f
                    else -> 1f
                }
            },
        )
    }
}

/** Exact item count contributed by [swarmOverviewSection] inside a [LazyColumn], for scroll index math. */
internal fun swarmOverviewItemCount(summary: SwarmSummary?): Int =
    if (summary != null && summary.present) 2 else 0

/**
 * Swarm section inside [SessionOverviewSheet] (Coding Agent & standalone Chat).
 * Emits zero items when no Swarm is present.
 */
internal fun LazyListScope.swarmOverviewSection(
    summary: SwarmSummary?,
    members: List<SwarmMember>,
    fallbackWorkers: List<SwarmWorker>,
    boardMachineId: String?,
    fallbackMachineId: String?,
    currentSessionKey: SessionKey?,
    onOpenBoard: (SwarmBoardFilter) -> Unit,
    onOpenWorkerSession: ((SessionKey) -> Unit)?,
) {
    if (summary == null || !summary.present) return
    item(key = "section-swarm") {
        val res = LocalResources.current
        val workersText = pluralStringResource(R.plurals.chat_swarm_entry_workers_count, summary.workerCount, summary.workerCount)
        val statusText = swarmSummaryStatusLabel(res, summary)
        JSectionHeader(
            title = stringResource(R.string.chat_swarm_overview_section),
            trailing = stringResource(R.string.chat_swarm_overview_members_summary, workersText, statusText),
            leading = {
                JIcon(PersonaIcons.groupChat, null, size = Tokens.Size.markS, tint = PersonaTheme.palette.ink2, decorative = true)
            },
        )
    }
    item(key = "swarm-overview-card") {
        SwarmOverviewCard(
            summary = summary,
            members = members,
            fallbackWorkers = fallbackWorkers,
            boardMachineId = boardMachineId,
            fallbackMachineId = fallbackMachineId,
            currentSessionKey = currentSessionKey,
            onOpenBoard = onOpenBoard,
            onOpenWorkerSession = onOpenWorkerSession,
        )
    }
}

/** Column-based Swarm summary block for scrollable sheets (such as Assistant Session Info). */
@Composable
fun SwarmOverviewBlock(
    summary: SwarmSummary?,
    members: List<SwarmMember> = emptyList(),
    boardMachineId: String? = null,
    fallbackMachineId: String? = null,
    currentSessionKey: SessionKey? = null,
    onOpenBoard: (SwarmBoardFilter) -> Unit,
    onOpenWorkerSession: ((SessionKey) -> Unit)? = null,
    modifier: Modifier = Modifier,
) {
    if (summary == null || !summary.present) return
    val res = LocalResources.current
    val workersText = pluralStringResource(R.plurals.chat_swarm_entry_workers_count, summary.workerCount, summary.workerCount)
    val statusText = swarmSummaryStatusLabel(res, summary)
    Column(modifier.fillMaxWidth().padding(bottom = Tokens.Space.m)) {
        JSectionHeader(
            title = stringResource(R.string.chat_swarm_overview_section),
            trailing = stringResource(R.string.chat_swarm_overview_members_summary, workersText, statusText),
            leading = {
                JIcon(PersonaIcons.groupChat, null, size = Tokens.Size.markS, tint = PersonaTheme.palette.ink2, decorative = true)
            },
        )
        SwarmOverviewCard(
            summary = summary,
            members = members,
            fallbackWorkers = emptyList(),
            boardMachineId = boardMachineId,
            fallbackMachineId = fallbackMachineId,
            currentSessionKey = currentSessionKey,
            onOpenBoard = onOpenBoard,
            onOpenWorkerSession = onOpenWorkerSession,
        )
    }
}

@OptIn(ExperimentalLayoutApi::class)
@Composable
private fun SwarmOverviewCard(
    summary: SwarmSummary,
    members: List<SwarmMember>,
    fallbackWorkers: List<SwarmWorker>,
    boardMachineId: String?,
    fallbackMachineId: String?,
    currentSessionKey: SessionKey?,
    onOpenBoard: (SwarmBoardFilter) -> Unit,
    onOpenWorkerSession: ((SessionKey) -> Unit)?,
) {
    val palette = PersonaTheme.palette
    val type = PersonaTheme.type
    val workerMembers = remember(members) { members.filter { it.isWorker } }
    JGroupItem(GroupPosition.Single, Modifier.testTag("swarm-overview-card")) {
        Column(Modifier.fillMaxWidth()) {
            summary.title?.trim()?.takeIf(String::isNotEmpty)?.let { title ->
                Text(
                    text = title,
                    style = type.callout.copy(fontWeight = FontWeight.Medium),
                    color = palette.ink,
                    maxLines = 2,
                    overflow = TextOverflow.Ellipsis,
                    modifier = Modifier.padding(horizontal = rowPadding, vertical = Tokens.Space.s),
                )
            }
            if (workerMembers.isNotEmpty() || fallbackWorkers.isNotEmpty()) {
                FlowRow(
                    modifier = Modifier
                        .fillMaxWidth()
                        .padding(horizontal = rowPadding, vertical = Tokens.Space.xs),
                    horizontalArrangement = Arrangement.spacedBy(Tokens.Space.xs),
                    verticalArrangement = Arrangement.spacedBy(Tokens.Space.xs),
                ) {
                    if (workerMembers.isNotEmpty()) {
                        workerMembers.forEach { member ->
                            val targetKey = resolveSwarmMemberTarget(member, boardMachineId, fallbackMachineId, currentSessionKey)
                            val canJump = targetKey != null && onOpenWorkerSession != null
                            JChip(
                                text = member.name,
                                status = swarmMemberStatus(member.state),
                                role = Role.Button,
                                trailingIcon = if (canJump) PersonaIcons.open else null,
                                breathes = member.state == "working",
                                modifier = Modifier.testTag("swarm-overview-worker:${member.name}"),
                                onClick = {
                                    if (canJump) onOpenWorkerSession.invoke(targetKey)
                                    else onOpenBoard(SwarmBoardFilter.Member(member.name))
                                },
                            )
                        }
                    } else {
                        fallbackWorkers.forEach { worker ->
                            JChip(
                                text = worker.name,
                                status = swarmMemberStatus(worker.state),
                                role = Role.Button,
                                breathes = worker.state == "working",
                                modifier = Modifier.testTag("swarm-overview-worker:${worker.name}"),
                                onClick = { onOpenBoard(SwarmBoardFilter.Member(worker.name)) },
                            )
                        }
                    }
                }
            }
            JRow(
                title = stringResource(R.string.chat_swarm_overview_open_board),
                leadingIcon = PersonaIcons.groupChat,
                chevron = true,
                modifier = Modifier.testTag("swarm-overview-open-board"),
                onClick = { onOpenBoard(SwarmBoardFilter.All) },
            )
        }
    }
}

private fun LazyListState.isNearBottom(): Boolean {
    val total = layoutInfo.totalItemsCount
    if (total == 0) return true
    val lastVisible = layoutInfo.visibleItemsInfo.lastOrNull() ?: return true
    return lastVisible.index >= total - 2
}

/**
 * Native Compose Live Swarm Board bottom sheet shared by Coding Agent sessions and Persona Assistant
 * conversations. Polls incrementally (`since_seq`) only while the sheet is open, the lifecycle is at
 * least `STARTED`, and `state.active == true`; automatically cancels polling on close/background/end.
 */
@Composable
fun LiveSwarmBoardSheet(
    target: SwarmBoardTarget,
    api: SwarmBoardApi,
    onDismiss: () -> Unit,
    initialFilter: SwarmBoardFilter = SwarmBoardFilter.All,
    fallbackMachineId: String? = null,
    currentSessionKey: SessionKey? = null,
    onOpenWorkerSession: ((SessionKey) -> Unit)? = null,
    pollIntervalMillis: Long = SWARM_BOARD_POLL_INTERVAL_MS,
) {
    val controller = remember(target, api) { SwarmBoardController(target, api, initialFilter = initialFilter) }
    val state by controller.state.collectAsStateWithLifecycle()
    val scope = rememberCoroutineScope()
    val lifecycleState by LocalLifecycleOwner.current.lifecycle.currentStateAsState()
    val expandedSeqs = remember(target) { mutableStateMapOf<Long, Boolean>() }
    val listState = rememberLazyListState()
    var hasInitialScrolled by remember(target) { mutableStateOf(false) }
    var lastTrackedSeq by remember(target) { mutableLongStateOf(0L) }
    var unseenNewCount by remember(target) { mutableIntStateOf(0) }

    LaunchedEffect(controller) {
        controller.loadInitial()
    }

    LaunchedEffect(controller, state.active, lifecycleState, pollIntervalMillis) {
        if (!state.active || !lifecycleState.isAtLeast(Lifecycle.State.STARTED)) return@LaunchedEffect
        while (true) {
            delay(pollIntervalMillis)
            controller.refresh(manual = false)
        }
    }

    // Auto-scroll to latest on first load; on incremental updates, follow if near bottom or surface floating jump pill.
    LaunchedEffect(state.hasLoadedData, state.latestSeq, state.filteredMessages.size) {
        if (!state.hasLoadedData) return@LaunchedEffect
        if (!hasInitialScrolled) {
            hasInitialScrolled = true
            lastTrackedSeq = state.latestSeq
            if (state.filteredMessages.isNotEmpty()) {
                val total = snapshotFlow { listState.layoutInfo.totalItemsCount }.first { it > 0 }
                listState.scrollToItem((total - 1).coerceAtLeast(0))
            }
            return@LaunchedEffect
        }
        val prevSeq = lastTrackedSeq
        if (state.latestSeq > prevSeq) {
            val newlyArrived = state.filteredMessages.count { it.seq > prevSeq }
            lastTrackedSeq = state.latestSeq
            if (newlyArrived > 0) {
                val total = listState.layoutInfo.totalItemsCount
                if (listState.isNearBottom() && total > 0) {
                    listState.animateScrollToItem((total - 1).coerceAtLeast(0))
                    unseenNewCount = 0
                } else {
                    unseenNewCount += newlyArrived
                }
            }
        }
    }

    // Clear unseen counter as soon as the user scrolls back near the latest message.
    LaunchedEffect(listState) {
        snapshotFlow { listState.isNearBottom() }
            .distinctUntilChanged()
            .collect { nearBottom ->
                if (nearBottom) unseenNewCount = 0
            }
    }

    JSheet(onDismiss = onDismiss, scrollable = false) {
        LiveSwarmBoardContent(
            state = state,
            listState = listState,
            expandedSeqs = expandedSeqs,
            unseenNewCount = unseenNewCount,
            fallbackMachineId = fallbackMachineId,
            currentSessionKey = currentSessionKey,
            onRefresh = { scope.launch { controller.refresh(manual = true) } },
            onSelectFilter = { next ->
                unseenNewCount = 0
                controller.setFilter(next)
            },
            onClearFilter = {
                unseenNewCount = 0
                controller.clearFilter()
            },
            onToggleExpand = { seq -> expandedSeqs[seq] = !(expandedSeqs[seq] ?: false) },
            onJumpToLatest = {
                unseenNewCount = 0
                scope.launch {
                    val total = listState.layoutInfo.totalItemsCount
                    if (total > 0) listState.animateScrollToItem((total - 1).coerceAtLeast(0))
                }
            },
            onOpenWorkerSession = onOpenWorkerSession?.let { open ->
                { key ->
                    onDismiss()
                    open(key)
                }
            },
        )
    }
}

@Composable
internal fun LiveSwarmBoardContent(
    state: SwarmBoardUiState,
    listState: LazyListState = rememberLazyListState(),
    expandedSeqs: Map<Long, Boolean> = emptyMap(),
    unseenNewCount: Int = 0,
    todayDatePrefix: String = remember { LocalDate.now().toString() },
    fallbackMachineId: String? = null,
    currentSessionKey: SessionKey? = null,
    onRefresh: () -> Unit = {},
    onSelectFilter: (SwarmBoardFilter) -> Unit = {},
    onClearFilter: () -> Unit = {},
    onToggleExpand: (Long) -> Unit = {},
    onJumpToLatest: () -> Unit = {},
    onOpenWorkerSession: ((SessionKey) -> Unit)? = null,
) {
    val palette = PersonaTheme.palette
    val type = PersonaTheme.type
    val res = LocalResources.current
    val sheetTitle = state.swarm?.title?.trim()?.takeIf(String::isNotEmpty)
        ?: state.plan?.goal?.title?.trim()?.takeIf(String::isNotEmpty)
        ?: stringResource(R.string.chat_swarm_board_title)
    val membersByName = remember(state.members) { state.members.associateBy { it.name } }
    val selectedMember = remember(state.filter, membersByName) {
        (state.filter as? SwarmBoardFilter.Member)?.let { membersByName[it.name] }
    }
    val selectedThread = remember(state.filter, state.plan) {
        (state.filter as? SwarmBoardFilter.Thread)?.let { f -> state.plan?.threads?.firstOrNull { it.id == f.threadId } }
    }
    val filteredMessages = state.filteredMessages
    val showPlanCard = remember(state.plan, sheetTitle) {
        val plan = state.plan ?: return@remember false
        val dedupedGoalTitle = plan.goal?.title?.trim()?.takeIf { it.isNotEmpty() && !it.equals(sheetTitle.trim(), ignoreCase = true) }
        val goalLine = plan.goal?.line?.trim()?.takeIf(String::isNotEmpty)
        dedupedGoalTitle != null || goalLine != null || plan.threads.isNotEmpty()
    }

    Column(Modifier.fillMaxWidth().testTag("swarm-board-sheet")) {
        // Header row: title, streamlined status badge + worker count (working count), manual refresh button.
        Row(
            modifier = Modifier.fillMaxWidth().padding(bottom = Tokens.Space.s),
            verticalAlignment = Alignment.CenterVertically,
            horizontalArrangement = Arrangement.spacedBy(Tokens.Space.s),
        ) {
            Column(Modifier.weight(1f), verticalArrangement = Arrangement.spacedBy(Tokens.Space.xs)) {
                Text(
                    text = sheetTitle,
                    style = type.title,
                    color = palette.ink,
                    maxLines = 2,
                    overflow = TextOverflow.Ellipsis,
                    modifier = Modifier.testTag("swarm-board-title"),
                )
                if (state.present) {
                    Row(
                        verticalAlignment = Alignment.CenterVertically,
                        horizontalArrangement = Arrangement.spacedBy(Tokens.Space.xs),
                    ) {
                        if (state.active) {
                            JTag(
                                text = stringResource(R.string.chat_swarm_board_live_badge),
                                status = if (state.workingCount > 0) Status.Working else Status.Waiting,
                                modifier = Modifier.testTag("swarm-board-status-tag"),
                            )
                        } else {
                            JTag(
                                text = stringResource(R.string.chat_swarm_board_readonly_ended),
                                tone = Tone.Neutral,
                                modifier = Modifier.testTag("swarm-board-status-tag"),
                            )
                        }
                        if (state.workers.isNotEmpty()) {
                            val workersBase = pluralStringResource(
                                R.plurals.chat_swarm_entry_workers_count,
                                state.workers.size,
                                state.workers.size,
                            )
                            val workersSummary = if (state.workingCount > 0) {
                                stringResource(R.string.chat_swarm_workers_working_summary, workersBase, state.workingCount)
                            } else {
                                workersBase
                            }
                            Text(
                                text = workersSummary,
                                style = type.caption,
                                color = palette.ink2,
                                maxLines = 1,
                                overflow = TextOverflow.Ellipsis,
                                modifier = Modifier.testTag("swarm-board-workers-summary"),
                            )
                        }
                    }
                }
            }
            if (state.refreshing) {
                Box(Modifier.size(Tokens.MinTouch.android), contentAlignment = Alignment.Center) {
                    JSpinner(Modifier.size(Tokens.Size.badge))
                }
            } else {
                JIconButton(
                    icon = PersonaIcons.retry,
                    contentDescription = stringResource(R.string.chat_swarm_board_refresh),
                    onClick = onRefresh,
                    enabled = !state.loading,
                    modifier = Modifier.testTag("swarm-board-refresh"),
                )
            }
        }

        when {
            state.loading && !state.hasLoadedData -> {
                Box(Modifier.fillMaxWidth().padding(vertical = Tokens.Space.xl), contentAlignment = Alignment.Center) {
                    JLoading()
                }
            }
            state.forbidden -> {
                JNotice(
                    text = state.error?.takeIf(String::isNotBlank) ?: stringResource(R.string.chat_swarm_forbidden),
                    status = Status.NeedsYou,
                    icon = PersonaIcons.error,
                    modifier = Modifier.padding(vertical = Tokens.Space.s).testTag("swarm-board-forbidden"),
                )
            }
            state.unsupported -> {
                JNotice(
                    text = stringResource(R.string.chat_swarm_unavailable),
                    status = Status.Unknown,
                    icon = PersonaIcons.info,
                    modifier = Modifier.padding(vertical = Tokens.Space.s).testTag("swarm-board-unavailable"),
                )
            }
            state.error != null && !state.hasLoadedData -> {
                JNotice(
                    text = state.error.takeIf(String::isNotBlank) ?: stringResource(R.string.chat_swarm_load_failed),
                    status = Status.NeedsYou,
                    icon = PersonaIcons.error,
                    actionLabel = stringResource(R.string.chat_info_retry),
                    onAction = onRefresh,
                    modifier = Modifier.padding(vertical = Tokens.Space.s).testTag("swarm-board-error"),
                )
            }
            !state.present -> {
                JEmptyState(
                    title = stringResource(R.string.chat_swarm_unavailable),
                    description = stringResource(R.string.chat_swarm_empty_text),
                    icon = PersonaIcons.groupChat,
                    modifier = Modifier.testTag("swarm-board-not-present"),
                )
            }
            else -> {
                Box(Modifier.fillMaxWidth().weight(1f, fill = false)) {
                    LazyColumn(
                        modifier = Modifier.fillMaxWidth().testTag("swarm-board-list"),
                        state = listState,
                        contentPadding = PaddingValues(bottom = if (unseenNewCount > 0) Tokens.Size.box64 else Tokens.Space.xl),
                        verticalArrangement = Arrangement.spacedBy(Tokens.Space.s),
                    ) {
                        state.error?.takeIf(String::isNotBlank)?.let { refreshError ->
                            item(key = "refresh-error") {
                                JNotice(
                                    text = refreshError,
                                    status = Status.NeedsYou,
                                    icon = PersonaIcons.error,
                                    actionLabel = stringResource(R.string.chat_info_retry),
                                    onAction = onRefresh,
                                    inlineAction = true,
                                    modifier = Modifier.testTag("swarm-board-refresh-error"),
                                )
                            }
                        }

                        // Plan goal & threads section (deduplicated against sheet title).
                        if (showPlanCard) {
                            state.plan?.let { plan ->
                                item(key = "plan-section") {
                                    SwarmPlanCard(
                                        plan = plan,
                                        sheetTitle = sheetTitle,
                                        activeFilter = state.filter,
                                        selectedThread = selectedThread,
                                        onSelectThread = { threadId -> onSelectFilter(SwarmBoardFilter.Thread(threadId)) },
                                    )
                                }
                            }
                        }

                        // Member roster filter chips.
                        if (state.members.isNotEmpty()) {
                            item(key = "members-roster") {
                                SwarmMemberRosterRow(
                                    members = state.members,
                                    totalMessages = state.messages.size,
                                    activeFilter = state.filter,
                                    onSelectAll = onClearFilter,
                                    onSelectMember = { name -> onSelectFilter(SwarmBoardFilter.Member(name)) },
                                )
                            }
                        }

                        // Focused member detail card with task brief & optional direct child-session jump.
                        if (selectedMember != null) {
                            item(key = "member-detail:${selectedMember.name}") {
                                SwarmSelectedMemberCard(
                                    member = selectedMember,
                                    taskBrief = state.plan?.tasks?.get(selectedMember.name),
                                    boardMachineId = state.machineId,
                                    fallbackMachineId = fallbackMachineId,
                                    currentSessionKey = currentSessionKey,
                                    onOpenWorkerSession = onOpenWorkerSession,
                                )
                            }
                        }

                        // History / truncation hints.
                        if (state.hasMore || state.truncated) {
                            item(key = "truncation-note") {
                                val note = buildString {
                                    if (state.hasMore) append(stringResource(R.string.chat_swarm_history_trimmed))
                                    if (state.truncated) {
                                        if (isNotEmpty()) append(" ")
                                        append(stringResource(R.string.chat_swarm_content_truncated))
                                    }
                                }
                                Text(
                                    text = note,
                                    style = type.caption,
                                    color = palette.ink3,
                                    modifier = Modifier.padding(horizontal = Tokens.Space.xs).testTag("swarm-board-truncation-note"),
                                )
                            }
                        }

                        // Board feed header + messages (or empty state).
                        item(key = "messages-header") {
                            JSectionHeader(
                                title = stringResource(R.string.chat_swarm_messages_label),
                                count = filteredMessages.size,
                                sub = true,
                            )
                        }

                        if (filteredMessages.isEmpty()) {
                            item(key = "messages-empty") {
                                val filtered = state.filter != SwarmBoardFilter.All
                                JEmptyState(
                                    title = stringResource(if (filtered) R.string.chat_swarm_filtered_empty_title else R.string.chat_swarm_empty_title),
                                    description = stringResource(if (filtered) R.string.chat_swarm_filtered_empty_text else R.string.chat_swarm_empty_text),
                                    icon = PersonaIcons.groupChat,
                                    action = if (filtered) ({
                                        JButton(
                                            text = stringResource(R.string.chat_swarm_show_all_action),
                                            onClick = onClearFilter,
                                            kind = JButtonKind.Secondary,
                                            size = JButtonSize.Small,
                                        )
                                    }) else null,
                                    modifier = Modifier.testTag("swarm-board-empty"),
                                )
                            }
                        } else {
                            items(
                                items = filteredMessages,
                                key = { msg -> "msg:${msg.seq}:${msg.agent}:${msg.time.orEmpty()}" },
                            ) { msg ->
                                val speaker = membersByName[msg.agent]
                                val isExpanded = expandedSeqs[msg.seq] == true
                                SwarmMessageCard(
                                    message = msg,
                                    speaker = speaker,
                                    sessionId = state.sessionId.orEmpty(),
                                    expanded = isExpanded,
                                    isNew = state.isNewMessage(msg.seq),
                                    todayDatePrefix = todayDatePrefix,
                                    res = res,
                                    onToggleExpand = { onToggleExpand(msg.seq) },
                                    onSpeakerClick = { onSelectFilter(SwarmBoardFilter.Member(msg.agent)) },
                                )
                            }
                        }
                    }

                    if (unseenNewCount > 0) {
                        SwarmJumpToLatestPill(
                            count = unseenNewCount,
                            onClick = onJumpToLatest,
                            modifier = Modifier
                                .align(Alignment.BottomCenter)
                                .padding(bottom = Tokens.Space.m),
                        )
                    }
                }
            }
        }
    }
}

@Composable
private fun SwarmJumpToLatestPill(
    count: Int,
    onClick: () -> Unit,
    modifier: Modifier = Modifier,
) {
    val palette = PersonaTheme.palette
    val type = PersonaTheme.type
    val label = pluralStringResource(R.plurals.chat_swarm_new_messages_jump, count, count)
    Row(
        modifier = modifier
            .shadow(Tokens.Space.Standard.xs, CircleShape)
            .clip(CircleShape)
            .background(palette.action)
            .clickable(role = Role.Button, onClick = onClick)
            .heightIn(min = Tokens.Size.slimBar)
            .padding(horizontal = Tokens.Space.m, vertical = Tokens.Space.xs)
            .testTag("swarm-board-jump-latest"),
        verticalAlignment = Alignment.CenterVertically,
        horizontalArrangement = Arrangement.spacedBy(Tokens.Space.xs),
    ) {
        Text(
            text = label,
            style = type.labelSmall.copy(fontWeight = FontWeight.SemiBold),
            color = palette.onAction,
            maxLines = 1,
        )
        JIcon(
            icon = PersonaIcons.down,
            contentDescription = null,
            size = Tokens.Size.markS,
            tint = palette.onAction,
            decorative = true,
        )
    }
}

@Composable
private fun SwarmPlanCard(
    plan: SwarmPlan,
    sheetTitle: String,
    activeFilter: SwarmBoardFilter,
    selectedThread: SwarmThread?,
    onSelectThread: (String) -> Unit,
) {
    val palette = PersonaTheme.palette
    val type = PersonaTheme.type
    val cardPad = swarmCardHorizontalPadding
    val dedupedGoalTitle = plan.goal?.title?.trim()?.takeIf {
        it.isNotEmpty() && !it.equals(sheetTitle.trim(), ignoreCase = true)
    }
    val goalLine = plan.goal?.line?.trim()?.takeIf(String::isNotEmpty)
    var goalExpanded by remember(goalLine) { mutableStateOf(false) }
    var goalHasOverflow by remember(goalLine) { mutableStateOf(false) }
    val goalCanToggle = goalLine != null && (goalHasOverflow || goalExpanded || goalLine.length > 100 || '\n' in goalLine)

    JGroupItem(GroupPosition.Single, Modifier.testTag("swarm-plan-card"), separate = true) {
        Column(
            modifier = Modifier.fillMaxWidth().padding(horizontal = cardPad, vertical = Tokens.Space.s),
            verticalArrangement = Arrangement.spacedBy(Tokens.Space.s),
        ) {
            if (dedupedGoalTitle != null || goalLine != null) {
                Column(verticalArrangement = Arrangement.spacedBy(Tokens.Space.xs)) {
                    if (dedupedGoalTitle != null) {
                        Row(
                            verticalAlignment = Alignment.CenterVertically,
                            horizontalArrangement = Arrangement.spacedBy(Tokens.Space.xs),
                        ) {
                            JIcon(PersonaIcons.goal, null, size = Tokens.Size.markS, tint = palette.accent, decorative = true)
                            Text(
                                text = dedupedGoalTitle,
                                style = type.callout.copy(fontWeight = FontWeight.SemiBold),
                                color = palette.ink,
                                maxLines = 2,
                                overflow = TextOverflow.Ellipsis,
                                modifier = Modifier.testTag("swarm-plan-goal-title"),
                            )
                        }
                    }
                    if (goalLine != null) {
                        Column(verticalArrangement = Arrangement.spacedBy(Tokens.Space.xxs)) {
                            Text(
                                text = goalLine,
                                style = type.caption,
                                color = palette.ink2,
                                maxLines = if (goalExpanded) Int.MAX_VALUE else 2,
                                overflow = TextOverflow.Ellipsis,
                                onTextLayout = { result ->
                                    if (!goalExpanded) goalHasOverflow = result.hasVisualOverflow
                                },
                                modifier = Modifier
                                    .fillMaxWidth()
                                    .then(
                                        if (goalCanToggle) Modifier.clickable(role = Role.Button) { goalExpanded = !goalExpanded }
                                        else Modifier,
                                    )
                                    .testTag("swarm-plan-goal-line"),
                            )
                            if (goalCanToggle) {
                                Row(
                                    modifier = Modifier
                                        .clip(RoundedCornerShape(PersonaTheme.shapes.chip))
                                        .clickable(role = Role.Button) { goalExpanded = !goalExpanded }
                                        .heightIn(min = Tokens.Space.Standard.xxl)
                                        .padding(horizontal = Tokens.Space.xs)
                                        .testTag("swarm-plan-goal-toggle"),
                                    verticalAlignment = Alignment.CenterVertically,
                                    horizontalArrangement = Arrangement.spacedBy(Tokens.Space.xxs),
                                ) {
                                    JIcon(
                                        icon = if (goalExpanded) PersonaIcons.collapse else PersonaIcons.expand,
                                        contentDescription = null,
                                        size = Tokens.Size.markS,
                                        tint = palette.link,
                                        decorative = true,
                                    )
                                    Text(
                                        text = stringResource(if (goalExpanded) R.string.chat_swarm_message_collapse else R.string.chat_swarm_message_expand),
                                        style = type.micro.copy(fontWeight = FontWeight.Medium),
                                        color = palette.link,
                                        maxLines = 1,
                                    )
                                }
                            }
                        }
                    }
                }
            }
            if (plan.threads.isNotEmpty()) {
                Column(verticalArrangement = Arrangement.spacedBy(Tokens.Space.xs)) {
                    Text(
                        text = stringResource(R.string.chat_swarm_threads_label),
                        style = type.caption.copy(fontWeight = FontWeight.Medium),
                        color = palette.ink3,
                    )
                    LazyRow(
                        modifier = Modifier.fillMaxWidth(),
                        horizontalArrangement = Arrangement.spacedBy(Tokens.Space.xs),
                    ) {
                        items(items = plan.threads, key = { "thread:${it.id}" }) { thread ->
                            val selected = (activeFilter as? SwarmBoardFilter.Thread)?.threadId == thread.id
                            JChip(
                                text = thread.title?.trim()?.takeIf(String::isNotEmpty) ?: thread.id,
                                selected = selected,
                                count = thread.tasks.size.takeIf { it > 0 },
                                modifier = Modifier.testTag("swarm-thread-chip:${thread.id}"),
                                onClick = { onSelectThread(thread.id) },
                            )
                        }
                    }
                    selectedThread?.let { thread ->
                        thread.goal?.trim()?.takeIf(String::isNotEmpty)?.let { threadGoal ->
                            Text(
                                text = threadGoal,
                                style = type.caption,
                                color = palette.ink2,
                                modifier = Modifier.padding(top = Tokens.Space.xs),
                            )
                        }
                        if (thread.tasks.isNotEmpty()) {
                            Text(
                                text = thread.tasks.joinToString(" · "),
                                style = type.caption,
                                color = palette.ink3,
                                maxLines = 2,
                                overflow = TextOverflow.Ellipsis,
                            )
                        }
                    }
                }
            }
        }
    }
}

@Composable
private fun SwarmMemberRosterRow(
    members: List<SwarmMember>,
    totalMessages: Int,
    activeFilter: SwarmBoardFilter,
    onSelectAll: () -> Unit,
    onSelectMember: (String) -> Unit,
) {
    LazyRow(
        modifier = Modifier.fillMaxWidth().testTag("swarm-member-roster"),
        horizontalArrangement = Arrangement.spacedBy(Tokens.Space.xs),
        contentPadding = PaddingValues(vertical = Tokens.Space.xs),
    ) {
        item(key = "filter:all") {
            JChip(
                text = stringResource(R.string.chat_swarm_filter_all),
                selected = activeFilter == SwarmBoardFilter.All,
                count = totalMessages.takeIf { it > 0 },
                modifier = Modifier.testTag("swarm-member-chip:all"),
                onClick = onSelectAll,
            )
        }
        items(items = members, key = { "member:${it.name}" }) { member ->
            val selected = (activeFilter as? SwarmBoardFilter.Member)?.name == member.name
            val modelSuffix = member.displayModel?.let { compactModelTag(it) }
            JChip(
                text = member.name,
                selected = selected,
                status = swarmMemberStatus(member.state),
                secondaryText = modelSuffix,
                breathes = member.state == "working",
                modifier = Modifier.testTag("swarm-member-chip:${member.name}"),
                onClick = { onSelectMember(member.name) },
            )
        }
    }
}

@OptIn(ExperimentalLayoutApi::class)
@Composable
private fun SwarmSelectedMemberCard(
    member: SwarmMember,
    taskBrief: String?,
    boardMachineId: String?,
    fallbackMachineId: String?,
    currentSessionKey: SessionKey?,
    onOpenWorkerSession: ((SessionKey) -> Unit)?,
) {
    val palette = PersonaTheme.palette
    val type = PersonaTheme.type
    val res = LocalResources.current
    val cardPad = swarmCardHorizontalPadding
    val targetKey = resolveSwarmMemberTarget(member, boardMachineId, fallbackMachineId, currentSessionKey)
    val canJump = targetKey != null && onOpenWorkerSession != null

    JGroupItem(GroupPosition.Single, Modifier.testTag("swarm-member-detail:${member.name}"), separate = true) {
        Column(
            modifier = Modifier.fillMaxWidth().padding(horizontal = cardPad, vertical = Tokens.Space.s),
            verticalArrangement = Arrangement.spacedBy(Tokens.Space.xs),
        ) {
            Row(
                modifier = Modifier.fillMaxWidth(),
                verticalAlignment = Alignment.CenterVertically,
                horizontalArrangement = Arrangement.spacedBy(Tokens.Space.s),
            ) {
                JStatusDot(swarmMemberStatus(member.state), breathes = member.state == "working")
                Text(
                    text = member.name,
                    style = type.callout.copy(fontWeight = FontWeight.SemiBold),
                    color = palette.ink,
                    maxLines = 1,
                    overflow = TextOverflow.Ellipsis,
                    modifier = Modifier.weight(1f),
                )
                if (canJump) {
                    JButton(
                        text = stringResource(R.string.chat_swarm_open_worker_session),
                        onClick = { onOpenWorkerSession.invoke(targetKey) },
                        kind = JButtonKind.Secondary,
                        size = JButtonSize.Small,
                        icon = PersonaIcons.open,
                        modifier = Modifier.testTag("swarm-member-open-session:${member.name}"),
                    )
                }
            }
            FlowRow(
                horizontalArrangement = Arrangement.spacedBy(Tokens.Space.xs),
                verticalArrangement = Arrangement.spacedBy(Tokens.Space.xs),
            ) {
                JTag(
                    text = swarmMemberStateLabel(res, member.state),
                    status = swarmMemberStatus(member.state),
                )
                JTag(
                    text = stringResource(
                        if (member.isCoordinator) R.string.chat_swarm_role_coordinator else R.string.chat_swarm_role_worker,
                    ),
                )
                member.displayModel?.let { model ->
                    JTag(text = model)
                }
            }
            taskBrief?.trim()?.takeIf(String::isNotEmpty)?.let { brief ->
                Text(
                    text = brief,
                    style = type.caption,
                    color = palette.ink2,
                )
            }
            val progressText = when {
                member.lastReadSeq > 0L && member.lastPostSeq > 0L ->
                    stringResource(R.string.chat_swarm_member_seq_progress, member.lastReadSeq, member.lastPostSeq)
                member.lastReadSeq > 0L ->
                    stringResource(R.string.chat_swarm_member_read_seq, member.lastReadSeq)
                else -> null
            }
            progressText?.let {
                Text(text = it, style = type.caption, color = palette.ink3)
            }
        }
    }
}

@Composable
private fun SwarmMessageCard(
    message: SwarmMessage,
    speaker: SwarmMember?,
    sessionId: String,
    expanded: Boolean,
    isNew: Boolean,
    todayDatePrefix: String,
    res: Resources,
    onToggleExpand: () -> Unit,
    onSpeakerClick: () -> Unit,
) {
    val palette = PersonaTheme.palette
    val type = PersonaTheme.type
    val shape = RoundedCornerShape(PersonaTheme.shapes.card)
    val cardPad = swarmCardHorizontalPadding
    val cardFill = palette.sunken
    val fadeBaseColor = cardFill.compositeOver(palette.surfaceOpaque)
    val isCoordinator = speaker?.isCoordinator == true || message.agent.equals("coordinator", ignoreCase = true)
    val accentBarColor = when {
        isNew -> palette.accent
        isCoordinator -> palette.ai.copy(alpha = 0.72f)
        else -> null
    }
    val isLong = remember(message.text) { isLongSwarmMessage(message.text) }
    val displayText = remember(message.text, expanded, isLong) {
        if (!isLong || expanded) message.text else swarmMessagePreview(message.text)
    }
    val formattedTime = remember(message.time, todayDatePrefix) {
        formatSwarmMessageShortTime(message.time, todayDatePrefix)
    }

    Column(
        modifier = Modifier
            .fillMaxWidth()
            .clip(shape)
            .background(cardFill)
            .border(Tokens.Size.line, palette.line, shape)
            .drawWithContent {
                drawContent()
                if (accentBarColor != null) {
                    drawRect(
                        color = accentBarColor,
                        topLeft = Offset.Zero,
                        size = Size(Tokens.Size.bar.toPx(), size.height),
                    )
                }
            }
            .padding(
                start = if (accentBarColor != null) cardPad + Tokens.Space.Standard.xxs else cardPad,
                end = cardPad,
                top = Tokens.Space.sm,
                bottom = Tokens.Space.sm,
            )
            .testTag("swarm-message:${message.seq}"),
        verticalArrangement = Arrangement.spacedBy(Tokens.Space.xs),
    ) {
        // Header: #seq, speaker pill (with live status dot), optional kind tag, short timestamp.
        Row(
            modifier = Modifier.fillMaxWidth(),
            verticalAlignment = Alignment.CenterVertically,
            horizontalArrangement = Arrangement.spacedBy(Tokens.Space.xs),
        ) {
            if (message.seq > 0L) {
                Text(
                    text = "#${message.seq}",
                    style = type.micro.copy(fontFamily = FontFamily.Monospace, fontWeight = FontWeight.SemiBold),
                    color = palette.ink3,
                    maxLines = 1,
                )
            }
            Row(
                modifier = Modifier
                    .clip(RoundedCornerShape(PersonaTheme.shapes.chip))
                    .clickable(role = Role.Button, onClick = onSpeakerClick)
                    .padding(horizontal = Tokens.Space.xs, vertical = Tokens.Space.Standard.xxs),
                verticalAlignment = Alignment.CenterVertically,
                horizontalArrangement = Arrangement.spacedBy(Tokens.Space.xs),
            ) {
                speaker?.let { JStatusDot(swarmMemberStatus(it.state), size = Tokens.Space.Standard.sm, breathes = false) }
                Text(
                    text = message.agent.ifBlank { res.getString(R.string.chat_swarm_member_state_unknown) },
                    style = type.labelSmall.copy(fontWeight = FontWeight.SemiBold),
                    color = if (isCoordinator) palette.ai else palette.ink,
                    maxLines = 1,
                    overflow = TextOverflow.Ellipsis,
                    modifier = Modifier.widthIn(max = Tokens.Size.box150),
                )
            }
            message.kind?.trim()?.takeIf(String::isNotEmpty)?.let { kind ->
                val isBrief = kind.equals("brief", ignoreCase = true)
                val kindLabel = if (isBrief) stringResource(R.string.chat_swarm_kind_brief) else kind
                JTag(text = kindLabel, tone = if (isBrief) Tone.Caution else Tone.Neutral)
            }
            Spacer(Modifier.weight(1f))
            formattedTime?.let { ts ->
                Text(
                    text = ts,
                    style = type.micro.copy(fontFamily = FontFamily.Monospace),
                    color = palette.ink3,
                    maxLines = 1,
                )
            }
        }

        // Body: reuses ChatMarkdown with subtle bottom fade veil when a long message is collapsed.
        if (displayText.isNotBlank()) {
            Box(Modifier.fillMaxWidth()) {
                ChatMarkdown(
                    text = displayText,
                    id = "swarm/$sessionId/${message.seq}/${if (expanded) "full" else "preview"}",
                    bodyStyle = type.callout,
                    color = palette.ink,
                    selectable = true,
                )
                if (isLong && !expanded) {
                    Box(
                        Modifier
                            .align(Alignment.BottomCenter)
                            .fillMaxWidth()
                            .height(Tokens.Space.Standard.xl)
                            .background(Brush.verticalGradient(listOf(fadeBaseColor.copy(alpha = 0f), fadeBaseColor))),
                    )
                }
            }
        }

        if (isLong) {
            Row(
                modifier = Modifier
                    .clip(RoundedCornerShape(PersonaTheme.shapes.chip))
                    .clickable(role = Role.Button, onClick = onToggleExpand)
                    .heightIn(min = Tokens.Size.slimBar)
                    .padding(horizontal = Tokens.Space.s, vertical = Tokens.Space.xs)
                    .testTag("swarm-message-toggle:${message.seq}"),
                verticalAlignment = Alignment.CenterVertically,
                horizontalArrangement = Arrangement.spacedBy(Tokens.Space.xs),
            ) {
                JIcon(
                    icon = if (expanded) PersonaIcons.collapse else PersonaIcons.expand,
                    contentDescription = null,
                    size = Tokens.Size.markS,
                    tint = palette.link,
                    decorative = true,
                )
                Text(
                    text = stringResource(if (expanded) R.string.chat_swarm_message_collapse else R.string.chat_swarm_message_expand),
                    style = type.labelSmall.copy(fontWeight = FontWeight.Medium),
                    color = palette.link,
                    maxLines = 1,
                )
            }
        }
    }
}

internal fun compactModelTag(model: String): String {
    val trimmed = model.trim()
    return if (trimmed.length <= 20) trimmed else trimmed.take(19) + "…"
}
