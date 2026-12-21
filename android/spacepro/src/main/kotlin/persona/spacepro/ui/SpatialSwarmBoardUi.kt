package persona.spacepro.ui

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
import androidx.compose.foundation.layout.heightIn
import androidx.compose.foundation.layout.padding
import androidx.compose.foundation.layout.size
import androidx.compose.foundation.layout.widthIn
import androidx.compose.foundation.lazy.LazyColumn
import androidx.compose.foundation.lazy.LazyRow
import androidx.compose.foundation.lazy.items
import androidx.compose.foundation.lazy.itemsIndexed
import androidx.compose.foundation.shape.CircleShape
import androidx.compose.foundation.shape.RoundedCornerShape
import androidx.compose.runtime.Composable
import androidx.compose.runtime.DisposableEffect
import androidx.compose.runtime.LaunchedEffect
import androidx.compose.runtime.getValue
import androidx.compose.runtime.mutableStateOf
import androidx.compose.runtime.remember
import androidx.compose.runtime.setValue
import androidx.compose.ui.Alignment
import androidx.compose.ui.Modifier
import androidx.compose.ui.draw.clip
import androidx.compose.ui.graphics.Color
import androidx.compose.ui.res.painterResource
import androidx.compose.ui.res.pluralStringResource
import androidx.compose.ui.res.stringResource
import androidx.compose.ui.text.font.FontWeight
import androidx.compose.ui.text.style.TextOverflow
import androidx.compose.ui.unit.Dp
import androidx.compose.ui.unit.dp
import com.pico.spatial.ui.design.Button
import com.pico.spatial.ui.design.ButtonDefaults
import com.pico.spatial.ui.design.Icon
import com.pico.spatial.ui.design.PicoTheme
import com.pico.spatial.ui.design.Text
import persona.core.contracts.Session
import persona.core.contracts.SwarmBoardResponse
import persona.core.contracts.SwarmMember
import persona.core.contracts.SwarmMessage
import persona.core.contracts.SwarmSummary
import persona.spacepro.R
import persona.spacepro.state.SpatialSwarmBoardModel
import persona.spacepro.state.SpatialSwarmBoardState
import persona.spacepro.state.SpatialSwarmReadStatus

/** Callbacks wiring the Wave 17 Live Swarm Board trigger and panel into any conversation surface. */
class SwarmBoardActions(
    val onProbeSummary: (Session, Long) -> Unit,
    val onOpenBoard: (Session, Long) -> Unit,
    val onCloseBoard: () -> Unit,
    val onRefreshBoard: () -> Unit,
    val onSelectMemberFilter: (String?) -> Unit,
    val onSelectThreadFilter: (String?) -> Unit,
    val onToggleOnlyNew: () -> Unit,
    val onToggleGoalExpanded: () -> Unit,
    val onOpenMemberSession: (SwarmMember, Long) -> Unit,
    val onVisibilityChanged: () -> Unit = {},
)

private fun SpatialPalette.swarmActiveGreenInk(): Color =
    if (isDark) positiveText else unreadText

/**
 * Progressive-disclosure Swarm Board entry strip and expandable Cloud Crystal live monitor panel.
 * Stays hidden on sessions without an attached Swarm so everyday Assistant conversations stay uncluttered.
 * Hides the redundant trigger row while the panel is open so vertical space goes cleanly to the board body.
 */
@Composable
fun SpatialSwarmBoardStripAndPanel(
    session: Session,
    swarmState: SpatialSwarmBoardState,
    actions: SwarmBoardActions,
    maxPanelHeight: Dp = 400.dp,
    modifier: Modifier = Modifier,
) {
    LaunchedEffect(session.key, session.assistant, session.manager, swarmState.hubGeneration, swarmState.reconnectEpoch) {
        actions.onProbeSummary(session, swarmState.hubGeneration)
    }
    DisposableEffect(session.key, session.assistant, session.manager) {
        onDispose { actions.onVisibilityChanged() }
    }
    val summary = swarmState.summaryFor(session)
    val isOpen = swarmState.isOpenFor(session)
    if (summary?.present != true && !isOpen) return

    Box(modifier = modifier.fillMaxWidth()) {
        if (isOpen) {
            SpatialSwarmBoardPanel(
                session = session,
                swarmState = swarmState,
                actions = actions,
                maxPanelHeight = maxPanelHeight,
            )
        } else {
            SpatialSwarmBoardTriggerRow(
                summary = summary,
                onOpen = { actions.onOpenBoard(session, swarmState.hubGeneration) },
            )
        }
    }
}

@Composable
private fun SpatialSwarmBoardTriggerRow(
    summary: SwarmSummary?,
    onOpen: () -> Unit,
) {
    val palette = LocalSpatialPalette.current
    val active = summary?.active == true
    val working = summary?.workingCount ?: 0
    val workers = summary?.workerCount ?: 0
    val title = summary?.title?.trim()?.takeIf(String::isNotEmpty)
        ?: stringResource(R.string.spacepro_swarm_board_title)
    val subtitle = when {
        working > 0 -> stringResource(R.string.spacepro_swarm_working_summary, working, workers)
        workers > 0 -> pluralStringResource(R.plurals.spacepro_swarm_worker_count, workers, workers)
        active -> stringResource(R.string.spacepro_swarm_state_active)
        else -> stringResource(R.string.spacepro_swarm_state_ended)
    }
    val activeGreen = palette.swarmActiveGreenInk()
    val dotColor = if (working > 0 || active) activeGreen else PicoTheme.colorScheme.labelTertiary

    Row(
        modifier = Modifier
            .fillMaxWidth()
            .clip(RoundedCornerShape(SpatialTokens.ControlRadius))
            .background(palette.cardSurface)
            .border(1.dp, palette.subtleBorder, RoundedCornerShape(SpatialTokens.ControlRadius))
            .spatialCompactHitTarget()
            .spatialAdaptiveHover(SpatialTokens.ControlRadius)
            .clickable(onClick = onOpen)
            .padding(horizontal = 14.dp, vertical = 10.dp),
        verticalAlignment = Alignment.CenterVertically,
        horizontalArrangement = Arrangement.spacedBy(10.dp),
    ) {
        Box(
            modifier = Modifier
                .size(10.dp)
                .clip(CircleShape)
                .background(dotColor),
        )
        Text(
            text = title,
            style = spatialBodyStyle().copy(fontWeight = FontWeight.SemiBold),
            color = PicoTheme.colorScheme.labelPrimary,
            maxLines = 1,
            overflow = TextOverflow.Ellipsis,
            modifier = Modifier.weight(1f, fill = false),
        )
        Text(
            text = subtitle,
            style = spatialMetaStyle(),
            color = if (working > 0 || active) activeGreen else PicoTheme.colorScheme.labelSecondary,
            maxLines = 1,
            overflow = TextOverflow.Ellipsis,
        )
        Spacer(modifier = Modifier.weight(1f))
        Text(
            text = stringResource(R.string.spacepro_swarm_open),
            style = spatialMetaStyle().copy(fontWeight = FontWeight.SemiBold),
            color = palette.strongAccentInk,
            maxLines = 1,
        )
    }
}

@OptIn(ExperimentalLayoutApi::class)
@Composable
private fun SpatialSwarmBoardPanel(
    session: Session,
    swarmState: SpatialSwarmBoardState,
    actions: SwarmBoardActions,
    maxPanelHeight: Dp,
) {
    val palette = LocalSpatialPalette.current
    val board = swarmState.board
    val sortedMembers = remember(board?.members) {
        SpatialSwarmBoardModel.sortedMembers(board?.members.orEmpty())
    }
    val threads = board?.plan?.threads.orEmpty()
    val selectedThread = remember(threads, swarmState.selectedThreadKey) {
        val key = swarmState.selectedThreadKey ?: return@remember null
        threads.withIndex().firstOrNull { (idx, t) -> SpatialSwarmBoardModel.threadKey(t, idx) == key }?.value
    }
    val filteredMessages = remember(
        swarmState.messages,
        swarmState.selectedMember,
        selectedThread,
        swarmState.onlyNew,
        swarmState.baselineSeq,
        swarmState.baselineInitialized,
    ) {
        SpatialSwarmBoardModel.filterMessages(
            messages = swarmState.messages,
            selectedMember = swarmState.selectedMember,
            selectedThread = selectedThread,
            onlyNew = swarmState.onlyNew,
            baselineSeq = swarmState.baselineSeq,
            baselineInitialized = swarmState.baselineInitialized,
        )
    }
    val coordinatorNames = remember(sortedMembers) {
        sortedMembers.filter { it.isCoordinator }.mapTo(HashSet()) { it.name }
    }

    Column(
        modifier = Modifier
            .fillMaxWidth()
            .heightIn(max = maxPanelHeight)
            .clip(RoundedCornerShape(SpatialTokens.CardRadius))
            .background(palette.cardSurface)
            .border(1.dp, palette.subtleBorder, RoundedCornerShape(SpatialTokens.CardRadius))
            .padding(horizontal = 16.dp, vertical = 14.dp),
        verticalArrangement = Arrangement.spacedBy(10.dp),
    ) {
        // Fixed compact header row: swarm title, live status badge, new-count badge, Refresh, Close
        SwarmPanelHeader(
            board = board,
            refreshing = swarmState.refreshing,
            newCount = swarmState.newMessagesSinceOpenCount,
            onRefresh = actions.onRefreshBoard,
            onClose = actions.onCloseBoard,
        )

        // Single scrollable body so expanded goals, wrapping thread filters, and banners never starve
        // or mid-glyph clip the message feed on any viewport height.
        LazyColumn(
            modifier = Modifier
                .fillMaxWidth()
                .weight(1f, fill = false),
            verticalArrangement = Arrangement.spacedBy(10.dp),
            contentPadding = PaddingValues(bottom = 4.dp),
        ) {
            swarmState.inlineError?.let { err ->
                item(key = "swarm_inline_error") {
                    SwarmStatusBanner(
                        text = err.detail ?: stringResource(R.string.spacepro_swarm_load_failed),
                        isError = true,
                        actionLabel = stringResource(R.string.spacepro_retry),
                        onAction = actions.onRefreshBoard,
                    )
                }
            }

            when (val status = swarmState.readStatus) {
                SpatialSwarmReadStatus.Idle,
                SpatialSwarmReadStatus.Loading -> {
                    item(key = "swarm_loading") {
                        Box(
                            modifier = Modifier
                                .fillMaxWidth()
                                .padding(vertical = 20.dp),
                            contentAlignment = Alignment.Center,
                        ) {
                            Text(
                                text = stringResource(R.string.spacepro_swarm_loading),
                                style = spatialBodyStyle(),
                                color = PicoTheme.colorScheme.labelSecondary,
                            )
                        }
                    }
                }
                SpatialSwarmReadStatus.Unsupported -> {
                    item(key = "swarm_unsupported") {
                        SwarmStatusBanner(
                            text = stringResource(R.string.spacepro_swarm_unsupported),
                            isError = false,
                        )
                    }
                }
                is SpatialSwarmReadStatus.Forbidden -> {
                    item(key = "swarm_forbidden") {
                        SwarmStatusBanner(
                            text = status.detail ?: stringResource(R.string.spacepro_swarm_forbidden),
                            isError = true,
                        )
                    }
                }
                is SpatialSwarmReadStatus.Failed -> {
                    item(key = "swarm_failed") {
                        SwarmStatusBanner(
                            text = status.detail ?: stringResource(R.string.spacepro_swarm_load_failed),
                            isError = true,
                            actionLabel = stringResource(R.string.spacepro_retry),
                            onAction = actions.onRefreshBoard,
                        )
                    }
                }
                SpatialSwarmReadStatus.Loaded -> {
                    if (board == null || !board.present) {
                        item(key = "swarm_empty") {
                            Box(
                                modifier = Modifier
                                    .fillMaxWidth()
                                    .padding(vertical = 18.dp),
                                contentAlignment = Alignment.Center,
                            ) {
                                Text(
                                    text = stringResource(R.string.spacepro_swarm_empty),
                                    style = spatialBodyStyle(),
                                    color = PicoTheme.colorScheme.labelSecondary,
                                )
                            }
                        }
                    } else {
                        board.plan?.goal?.takeIf { it.hasContent }?.let { goal ->
                            item(key = "swarm_goal") {
                                SwarmGoalCard(
                                    title = goal.title.orEmpty(),
                                    line = goal.line.orEmpty(),
                                    expanded = swarmState.goalExpanded,
                                    onToggle = actions.onToggleGoalExpanded,
                                )
                            }
                        }

                        if (sortedMembers.isNotEmpty()) {
                            item(key = "swarm_roster") {
                                LazyRow(
                                    modifier = Modifier.fillMaxWidth(),
                                    horizontalArrangement = Arrangement.spacedBy(8.dp),
                                ) {
                                    items(sortedMembers, key = { "${it.role}:${it.name}" }) { member ->
                                        val selected = swarmState.selectedMember == member.name
                                        val openable = SpatialSwarmBoardModel.canOpenMemberSession(
                                            member = member,
                                            board = board,
                                            currentSessionKey = session.key,
                                        ) != null
                                        SwarmMemberChip(
                                            member = member,
                                            selected = selected,
                                            openable = openable,
                                            onSelect = { actions.onSelectMemberFilter(member.name) },
                                            onOpenSession = {
                                                actions.onOpenMemberSession(member, swarmState.openGeneration)
                                            },
                                        )
                                    }
                                }
                            }
                        }

                        if (threads.isNotEmpty() || swarmState.newMessagesSinceOpenCount > 0 || swarmState.selectedMember != null) {
                            item(key = "swarm_filters") {
                                FlowRow(
                                    modifier = Modifier.fillMaxWidth(),
                                    horizontalArrangement = Arrangement.spacedBy(8.dp),
                                    verticalArrangement = Arrangement.spacedBy(6.dp),
                                ) {
                                    SwarmFilterChip(
                                        label = stringResource(R.string.spacepro_swarm_filter_all),
                                        selected = swarmState.selectedThreadKey == null &&
                                            swarmState.selectedMember == null &&
                                            !swarmState.onlyNew,
                                        onClick = {
                                            if (swarmState.selectedMember != null) actions.onSelectMemberFilter(null)
                                            if (swarmState.selectedThreadKey != null) actions.onSelectThreadFilter(null)
                                            if (swarmState.onlyNew) actions.onToggleOnlyNew()
                                        },
                                    )
                                    threads.forEachIndexed { idx, thread ->
                                        val key = SpatialSwarmBoardModel.threadKey(thread, idx)
                                        val label = thread.title?.trim()?.takeIf(String::isNotEmpty) ?: key
                                        SwarmFilterChip(
                                            label = label,
                                            selected = swarmState.selectedThreadKey == key,
                                            onClick = { actions.onSelectThreadFilter(key) },
                                        )
                                    }
                                    if (swarmState.newMessagesSinceOpenCount > 0 || swarmState.onlyNew) {
                                        SwarmFilterChip(
                                            label = stringResource(
                                                R.string.spacepro_swarm_filter_only_new,
                                                swarmState.newMessagesSinceOpenCount,
                                            ),
                                            selected = swarmState.onlyNew,
                                            onClick = actions.onToggleOnlyNew,
                                        )
                                    }
                                }
                            }
                        }

                        if (board.truncated) {
                            item(key = "swarm_truncated") {
                                Text(
                                    text = stringResource(R.string.spacepro_swarm_truncated_notice),
                                    style = spatialMetaStyle(),
                                    color = PicoTheme.colorScheme.labelTertiary,
                                )
                            }
                        }

                        if (filteredMessages.isEmpty()) {
                            item(key = "swarm_no_messages") {
                                Box(
                                    modifier = Modifier
                                        .fillMaxWidth()
                                        .padding(vertical = 16.dp),
                                    contentAlignment = Alignment.Center,
                                ) {
                                    Text(
                                        text = stringResource(R.string.spacepro_swarm_no_messages),
                                        style = spatialMetaStyle(),
                                        color = PicoTheme.colorScheme.labelSecondary,
                                    )
                                }
                            }
                        } else {
                            itemsIndexed(filteredMessages, key = { _, m -> "swarm_msg:${m.seq}" }) { _, msg ->
                                SwarmMessageRow(
                                    message = msg,
                                    isCoordinator = msg.agent in coordinatorNames ||
                                        msg.agent.equals("coordinator", ignoreCase = true),
                                    isNew = swarmState.baselineInitialized && msg.seq > swarmState.baselineSeq,
                                )
                            }
                        }
                    }
                }
            }
        }
    }
}

@Composable
private fun SwarmPanelHeader(
    board: SwarmBoardResponse?,
    refreshing: Boolean,
    newCount: Int,
    onRefresh: () -> Unit,
    onClose: () -> Unit,
) {
    val palette = LocalSpatialPalette.current
    val title = board?.swarm?.title?.trim()?.takeIf(String::isNotEmpty)
        ?: board?.plan?.goal?.title?.trim()?.takeIf(String::isNotEmpty)
        ?: stringResource(R.string.spacepro_swarm_board_title)
    val active = board != null && SpatialSwarmBoardModel.isBoardActive(board)
    val activeGreen = palette.swarmActiveGreenInk()
    Row(
        modifier = Modifier.fillMaxWidth(),
        verticalAlignment = Alignment.CenterVertically,
        horizontalArrangement = Arrangement.spacedBy(10.dp),
    ) {
        Text(
            text = title,
            style = spatialSubtitleStyle(),
            color = PicoTheme.colorScheme.labelPrimary,
            maxLines = 1,
            overflow = TextOverflow.Ellipsis,
            modifier = Modifier.weight(1f),
        )
        if (board?.present == true) {
            Box(
                modifier = Modifier
                    .clip(RoundedCornerShape(SpatialTokens.PillRadius))
                    .background(if (active) palette.selectedSurface else palette.controlFill)
                    .border(
                        width = 1.dp,
                        color = if (active) activeGreen.copy(alpha = 0.55f) else palette.subtleBorder,
                        shape = RoundedCornerShape(SpatialTokens.PillRadius),
                    )
                    .padding(horizontal = 10.dp, vertical = 4.dp),
            ) {
                Text(
                    text = stringResource(
                        if (active) R.string.spacepro_swarm_state_active else R.string.spacepro_swarm_state_ended,
                    ),
                    style = spatialMetaStyle().copy(fontWeight = FontWeight.SemiBold),
                    color = if (active) activeGreen else PicoTheme.colorScheme.labelSecondary,
                    maxLines = 1,
                )
            }
        }
        if (newCount > 0) {
            Box(
                modifier = Modifier
                    .clip(RoundedCornerShape(SpatialTokens.PillRadius))
                    .background(palette.accentFill)
                    .padding(horizontal = 9.dp, vertical = 4.dp),
            ) {
                Text(
                    text = stringResource(R.string.spacepro_swarm_new_badge, newCount),
                    style = spatialMetaStyle().copy(fontWeight = FontWeight.SemiBold),
                    color = Color.White,
                    maxLines = 1,
                )
            }
        }
        Button(
            onClick = onRefresh,
            enabled = !refreshing,
            size = ButtonDefaults.Small,
            modifier = Modifier.spatialCompactHitTarget(),
            colors = ButtonDefaults.buttonColors(
                containerColor = palette.controlFill,
                contentColor = PicoTheme.colorScheme.labelPrimary,
            ),
        ) {
            Text(
                text = stringResource(
                    if (refreshing) R.string.spacepro_swarm_refreshing else R.string.spacepro_swarm_refresh,
                ),
                style = spatialMetaStyle(),
                maxLines = 1,
            )
        }
        Button(
            onClick = onClose,
            size = ButtonDefaults.Small,
            modifier = Modifier.spatialCompactHitTarget(),
            colors = ButtonDefaults.buttonColors(
                containerColor = PicoTheme.colorScheme.fillTertiary,
                contentColor = PicoTheme.colorScheme.labelPrimary,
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

@Composable
private fun SwarmGoalCard(
    title: String,
    line: String,
    expanded: Boolean,
    onToggle: () -> Unit,
) {
    val palette = LocalSpatialPalette.current
    val isLong = line.length > 120
    Column(
        modifier = Modifier
            .fillMaxWidth()
            .clip(RoundedCornerShape(SpatialTokens.ControlRadius))
            .background(palette.readingInset)
            .border(1.dp, palette.subtleBorder, RoundedCornerShape(SpatialTokens.ControlRadius))
            .let { mod ->
                if (isLong) {
                    mod.spatialAdaptiveHover(SpatialTokens.ControlRadius).clickable(onClick = onToggle)
                } else mod
            }
            .padding(horizontal = 12.dp, vertical = 10.dp),
        verticalArrangement = Arrangement.spacedBy(4.dp),
    ) {
        if (title.isNotBlank()) {
            Text(
                text = title,
                style = spatialMetaStyle().copy(fontWeight = FontWeight.SemiBold),
                color = PicoTheme.colorScheme.labelPrimary,
                maxLines = 1,
                overflow = TextOverflow.Ellipsis,
            )
        }
        if (line.isNotBlank()) {
            Text(
                text = line,
                style = spatialMetaStyle(),
                color = PicoTheme.colorScheme.labelSecondary,
                maxLines = if (expanded || !isLong) Int.MAX_VALUE else 2,
                overflow = TextOverflow.Ellipsis,
            )
        }
    }
}

@Composable
private fun SwarmMemberChip(
    member: SwarmMember,
    selected: Boolean,
    openable: Boolean,
    onSelect: () -> Unit,
    onOpenSession: () -> Unit,
) {
    val palette = LocalSpatialPalette.current
    val normState = SpatialSwarmBoardModel.normalizeMemberState(member.state)
    val stateColor: Color = when (normState) {
        "working" -> palette.swarmActiveGreenInk()
        "waiting" -> palette.workingText
        else -> PicoTheme.colorScheme.labelSecondary
    }
    val stateLabel = when (normState) {
        "working" -> stringResource(R.string.spacepro_swarm_member_working)
        "waiting" -> stringResource(R.string.spacepro_swarm_member_waiting)
        "stopped" -> stringResource(R.string.spacepro_swarm_member_stopped)
        else -> stringResource(R.string.spacepro_swarm_member_unknown)
    }
    val containerBg = if (selected) palette.selectedSurface else palette.readingInset
    val containerBorder = if (selected) palette.accent else palette.subtleBorder

    Row(
        modifier = Modifier
            .clip(RoundedCornerShape(SpatialTokens.ControlRadius))
            .background(containerBg)
            .border(if (selected) 1.5.dp else 1.dp, containerBorder, RoundedCornerShape(SpatialTokens.ControlRadius))
            .spatialCompactHitTarget()
            .spatialAdaptiveHover(SpatialTokens.ControlRadius)
            .clickable(onClick = onSelect)
            .padding(horizontal = 12.dp, vertical = 8.dp),
        verticalAlignment = Alignment.CenterVertically,
        horizontalArrangement = Arrangement.spacedBy(8.dp),
    ) {
        Box(
            modifier = Modifier
                .size(8.dp)
                .clip(CircleShape)
                .background(stateColor),
        )
        Column(verticalArrangement = Arrangement.spacedBy(2.dp)) {
            Row(
                verticalAlignment = Alignment.CenterVertically,
                horizontalArrangement = Arrangement.spacedBy(6.dp),
            ) {
                Text(
                    text = member.name.ifBlank { stringResource(R.string.spacepro_swarm_member_unknown) },
                    style = spatialMetaStyle().copy(fontWeight = FontWeight.SemiBold),
                    color = PicoTheme.colorScheme.labelPrimary,
                    maxLines = 1,
                )
                if (member.isCoordinator) {
                    Text(
                        text = stringResource(R.string.spacepro_swarm_role_coordinator),
                        style = spatialMetaStyle().copy(fontWeight = FontWeight.Medium),
                        color = palette.strongAccentInk,
                        maxLines = 1,
                    )
                }
            }
            val meta = buildList {
                add(stateLabel)
                member.displayModel?.let(::add)
            }.joinToString(" · ")
            Text(
                text = meta,
                style = spatialMetaStyle(),
                color = stateColor,
                maxLines = 1,
                overflow = TextOverflow.Ellipsis,
                modifier = Modifier.widthIn(max = 220.dp),
            )
        }
        if (openable) {
            Button(
                onClick = onOpenSession,
                size = ButtonDefaults.Small,
                modifier = Modifier.spatialCompactHitTarget(),
                colors = ButtonDefaults.buttonColors(
                    containerColor = palette.accentFill,
                    contentColor = Color.White,
                ),
            ) {
                Text(
                    text = stringResource(R.string.spacepro_swarm_open_worker),
                    style = spatialMetaStyle().copy(fontWeight = FontWeight.SemiBold),
                    maxLines = 1,
                )
            }
        }
    }
}

@Composable
private fun SwarmFilterChip(
    label: String,
    selected: Boolean,
    onClick: () -> Unit,
) {
    val palette = LocalSpatialPalette.current
    Box(
        modifier = Modifier
            .clip(RoundedCornerShape(SpatialTokens.PillRadius))
            .background(if (selected) palette.accentFill else palette.controlFill)
            .border(
                width = 1.dp,
                color = if (selected) palette.accentFill else palette.subtleBorder,
                shape = RoundedCornerShape(SpatialTokens.PillRadius),
            )
            .spatialCompactHitTarget()
            .spatialAdaptiveHover(SpatialTokens.PillRadius)
            .clickable(onClick = onClick)
            .padding(horizontal = 12.dp, vertical = 6.dp),
        contentAlignment = Alignment.Center,
    ) {
        Text(
            text = label,
            style = spatialMetaStyle().copy(fontWeight = if (selected) FontWeight.SemiBold else FontWeight.Normal),
            color = if (selected) Color.White else PicoTheme.colorScheme.labelPrimary,
            maxLines = 1,
        )
    }
}

@Composable
private fun SwarmMessageRow(
    message: SwarmMessage,
    isCoordinator: Boolean,
    isNew: Boolean,
) {
    val palette = LocalSpatialPalette.current
    var expanded by remember(message.seq) { mutableStateOf(false) }
    val isLong = message.text.length > 260
    val rowBg = if (isNew) palette.selectedSurface else palette.readingInset
    val rowBorder = if (isNew) palette.accent else palette.subtleBorder
    val accentInk = palette.strongAccentInk

    Column(
        modifier = Modifier
            .fillMaxWidth()
            .clip(RoundedCornerShape(SpatialTokens.ControlRadius))
            .background(rowBg)
            .border(if (isNew) 1.5.dp else 1.dp, rowBorder, RoundedCornerShape(SpatialTokens.ControlRadius))
            .let { mod ->
                if (isLong) {
                    mod.spatialAdaptiveHover(SpatialTokens.ControlRadius).clickable { expanded = !expanded }
                } else mod
            }
            .padding(horizontal = 12.dp, vertical = 10.dp),
        verticalArrangement = Arrangement.spacedBy(6.dp),
    ) {
        Row(
            modifier = Modifier.fillMaxWidth(),
            verticalAlignment = Alignment.CenterVertically,
            horizontalArrangement = Arrangement.spacedBy(8.dp),
        ) {
            Text(
                text = "#${message.seq}",
                style = spatialMetaStyle(),
                color = PicoTheme.colorScheme.labelTertiary,
                maxLines = 1,
            )
            Box(
                modifier = Modifier
                    .clip(RoundedCornerShape(6.dp))
                    .background(if (isCoordinator) palette.selectedSurface else palette.controlFill)
                    .border(
                        width = if (isCoordinator) 1.dp else 0.dp,
                        color = if (isCoordinator) accentInk.copy(alpha = 0.45f) else Color.Transparent,
                        shape = RoundedCornerShape(6.dp),
                    )
                    .padding(horizontal = 7.dp, vertical = 2.dp),
            ) {
                Text(
                    text = message.agent.ifBlank { stringResource(R.string.spacepro_swarm_member_unknown) },
                    style = spatialMetaStyle().copy(fontWeight = FontWeight.SemiBold),
                    color = if (isCoordinator) accentInk else PicoTheme.colorScheme.labelPrimary,
                    maxLines = 1,
                )
            }
            message.kind?.trim()?.takeIf(String::isNotEmpty)?.let { kind ->
                Text(
                    text = kind,
                    style = spatialMetaStyle(),
                    color = PicoTheme.colorScheme.labelSecondary,
                    maxLines = 1,
                )
            }
            Spacer(modifier = Modifier.weight(1f))
            message.time?.trim()?.takeIf(String::isNotEmpty)?.let { ts ->
                Text(
                    text = ts,
                    style = spatialMetaStyle(),
                    color = PicoTheme.colorScheme.labelTertiary,
                    maxLines = 1,
                )
            }
        }
        Text(
            text = message.text,
            style = spatialBodyStyle(),
            color = PicoTheme.colorScheme.labelPrimary,
            maxLines = if (expanded || !isLong) Int.MAX_VALUE else 5,
            overflow = TextOverflow.Ellipsis,
        )
        if (isLong) {
            Text(
                text = stringResource(
                    if (expanded) R.string.spacepro_swarm_show_less else R.string.spacepro_swarm_show_more,
                ),
                style = spatialMetaStyle().copy(fontWeight = FontWeight.SemiBold),
                color = accentInk,
                maxLines = 1,
            )
        }
    }
}

@Composable
private fun SwarmStatusBanner(
    text: String,
    isError: Boolean,
    actionLabel: String? = null,
    onAction: (() -> Unit)? = null,
) {
    val palette = LocalSpatialPalette.current
    Row(
        modifier = Modifier
            .fillMaxWidth()
            .clip(RoundedCornerShape(SpatialTokens.ControlRadius))
            .background(if (isError) palette.dangerContainer else palette.readingInset)
            .border(
                width = 1.dp,
                color = if (isError) palette.dangerAccent.copy(alpha = 0.65f) else palette.subtleBorder,
                shape = RoundedCornerShape(SpatialTokens.ControlRadius),
            )
            .padding(horizontal = 12.dp, vertical = 10.dp),
        verticalAlignment = Alignment.CenterVertically,
        horizontalArrangement = Arrangement.spacedBy(10.dp),
    ) {
        Icon(
            painter = painterResource(
                if (isError) android.R.drawable.ic_dialog_alert else android.R.drawable.ic_dialog_info,
            ),
            contentDescription = null,
            tint = if (isError) palette.dangerAccent else PicoTheme.colorScheme.labelSecondary,
            modifier = Modifier.size(18.dp),
        )
        Text(
            text = text,
            style = spatialMetaStyle(),
            color = if (isError) palette.dangerAccent else PicoTheme.colorScheme.labelSecondary,
            modifier = Modifier.weight(1f),
        )
        if (actionLabel != null && onAction != null) {
            Button(
                onClick = onAction,
                size = ButtonDefaults.Small,
                modifier = Modifier.spatialCompactHitTarget(),
                colors = ButtonDefaults.buttonColors(
                    containerColor = palette.controlFill,
                    contentColor = PicoTheme.colorScheme.labelPrimary,
                ),
            ) {
                Text(text = actionLabel, style = spatialMetaStyle(), maxLines = 1)
            }
        }
    }
}
