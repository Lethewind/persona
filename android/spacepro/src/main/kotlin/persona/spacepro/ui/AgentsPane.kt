package persona.spacepro.ui

import androidx.compose.foundation.background
import androidx.compose.foundation.clickable
import androidx.compose.foundation.layout.Arrangement
import androidx.compose.foundation.layout.Box
import androidx.compose.foundation.layout.Column
import androidx.compose.foundation.layout.PaddingValues
import androidx.compose.foundation.layout.Row
import androidx.compose.foundation.layout.Spacer
import androidx.compose.foundation.layout.defaultMinSize
import androidx.compose.foundation.layout.fillMaxSize
import androidx.compose.foundation.layout.fillMaxWidth
import androidx.compose.foundation.layout.padding
import androidx.compose.foundation.layout.size
import androidx.compose.foundation.lazy.LazyColumn
import androidx.compose.foundation.lazy.items
import androidx.compose.foundation.lazy.itemsIndexed
import androidx.compose.foundation.shape.RoundedCornerShape
import androidx.compose.runtime.Composable
import androidx.compose.runtime.LaunchedEffect
import androidx.compose.runtime.getValue
import androidx.compose.runtime.mutableStateOf
import androidx.compose.runtime.remember
import androidx.compose.runtime.setValue
import androidx.compose.ui.Alignment
import androidx.compose.ui.Modifier
import androidx.compose.ui.draw.clip
import androidx.compose.ui.res.painterResource
import androidx.compose.ui.res.stringResource
import androidx.compose.ui.semantics.Role
import androidx.compose.ui.semantics.semantics
import androidx.compose.ui.semantics.stateDescription
import androidx.compose.ui.text.font.FontWeight
import androidx.compose.ui.text.style.TextOverflow
import androidx.compose.ui.unit.dp
import com.pico.spatial.ui.design.Button
import com.pico.spatial.ui.design.ButtonDefaults
import com.pico.spatial.ui.design.Divider
import com.pico.spatial.ui.design.Icon
import com.pico.spatial.ui.design.PicoTheme
import com.pico.spatial.ui.design.Text
import com.pico.spatial.ui.foundation.hover.spatialHoverEffect
import kotlinx.coroutines.CancellationException
import persona.core.contracts.AgentState
import persona.core.contracts.Machine
import persona.core.contracts.Session
import persona.core.contracts.SessionKey
import persona.core.contracts.api.AgentLauncher
import persona.core.contracts.api.ConnectionState
import persona.spacepro.R
import persona.spacepro.state.AgentQuickFilter
import persona.spacepro.state.MachineAgentTree
import persona.spacepro.state.SpatialUiState
import persona.spacepro.state.WorkspaceMode

data class AgentTreeSection(
    val groupKey: String,
    val machineId: String,
    val machineName: String,
    val repoLabel: String,
    val worktreeLabel: String,
    val sessions: List<Session>,
    val needsYouCount: Int,
    val workingCount: Int,
) {
    val displayTitle: String
        get() = if (worktreeLabel.isBlank() || worktreeLabel.equals(repoLabel, ignoreCase = true)) {
            repoLabel
        } else {
            "$repoLabel · $worktreeLabel"
        }
}

/**
 * Pure Kotlin grouping policy for `AgentsPane` over [SpatialUiState.agentTree].
 * Stays flat for single-repo workspaces; groups by Computer → Repo → Worktree when `>= 2` buckets exist.
 */
object SpatialAgentsGrouping {
    fun buildSections(tree: List<MachineAgentTree>): List<AgentTreeSection> = buildList {
        tree.forEach { machine ->
            machine.repos.forEach { repo ->
                repo.worktrees.forEach { wt ->
                    if (wt.sessions.isEmpty()) return@forEach
                    add(
                        AgentTreeSection(
                            groupKey = "${machine.machineId}::${repo.repoLabel}::${wt.cwd}::${wt.worktreeLabel}",
                            machineId = machine.machineId,
                            machineName = machine.machineName,
                            repoLabel = repo.repoLabel,
                            worktreeLabel = wt.worktreeLabel,
                            sessions = wt.sessions,
                            needsYouCount = wt.sessions.count { it.foldedState == AgentState.NeedsYou },
                            workingCount = wt.sessions.count { it.foldedState == AgentState.Working },
                        ),
                    )
                }
            }
        }
    }

    fun shouldGroupByTree(tree: List<MachineAgentTree>): Boolean {
        val sections = buildSections(tree)
        return sections.size >= 2 && sections.sumOf { it.sessions.size } >= 2
    }
}

@Composable
fun AgentsPane(
    state: SpatialUiState,
    onSelectFilter: (AgentQuickFilter) -> Unit,
    onInspectSession: (SessionKey) -> Unit,
    onPopOutSession: (SessionKey) -> Unit = {},
    onOpenRemoteScreen: (Machine) -> Unit = {},
    loadLaunchers: suspend (String) -> List<AgentLauncher>,
    onStartQuickAgent: (String, AgentLauncher) -> Unit,
    onOpenConnectionSettings: () -> Unit,
    onRefreshArchivedSessions: () -> Unit = {},
    onRestoreArchivedSession: (SessionKey) -> Unit = {},
) {
    val palette = LocalSpatialPalette.current
    val sessions = remember(state.sessions, state.selectedMachineFilterId, state.agentFilter, state.agentLifecycle) {
        state.filteredAgentSessions
    }
    val machines = remember(state.machines) { state.machines.associateBy { it.id } }
    val target = if (state.selectedMachineFilterId == null) state.machines.firstOrNull { it.online } else machines[state.selectedMachineFilterId]
    val live = state.workspaceMode as? WorkspaceMode.Live
    val livePresentation = live?.connectionState?.spatialPresentation()
    var choosingLauncher by remember(live?.hubId, target?.id, live?.connectionState) { mutableStateOf(false) }
    var archivedExpanded by remember(live?.hubId) { mutableStateOf(false) }
    val archivedForFilter = remember(state.agentLifecycle.archivedSessions, state.selectedMachineFilterId) {
        state.agentLifecycle.archivedSessions.filter { session ->
            state.selectedMachineFilterId == null || session.machineId == state.selectedMachineFilterId
        }
    }
    LaunchedEffect(archivedExpanded, state.agentLifecycle.archivesSupported) {
        if (archivedExpanded && state.agentLifecycle.archivesSupported && !state.agentLifecycle.archivesLoading) {
            onRefreshArchivedSessions()
        }
    }

    Column(
        modifier = Modifier.fillMaxSize().padding(horizontal = 24.dp, vertical = 12.dp),
        verticalArrangement = Arrangement.spacedBy(SpatialTokens.GapMin),
    ) {
        Row(
            modifier = Modifier.fillMaxWidth(),
            verticalAlignment = Alignment.CenterVertically,
            horizontalArrangement = Arrangement.spacedBy(SpatialTokens.GapMin),
        ) {
            Row(
                modifier = Modifier
                    .adaptiveGlassSurface(fill = palette.controlFill, rim = palette.rimLight, radius = SpatialTokens.PillRadius)
                    .padding(3.dp),
            ) {
                SpatialEntries.agentFilters.forEach { filter ->
                    val title = when (filter) {
                        AgentQuickFilter.All -> R.string.spacepro_filter_all
                        AgentQuickFilter.NeedsYou -> R.string.spacepro_filter_needs_you
                        AgentQuickFilter.Working -> R.string.spacepro_filter_working
                    }
                    SpatialSegment(stringResource(title), selected = state.agentFilter == filter) {
                        onSelectFilter(filter)
                    }
                }
            }
            Spacer(modifier = Modifier.weight(1f))
            if (live?.connectionState == ConnectionState.Online && target?.online == true) {
                Button(
                    onClick = { choosingLauncher = !choosingLauncher },
                    enabled = !state.startingQuickAgent,
                    size = ButtonDefaults.Regular,
                    modifier = Modifier.spatialHitTarget(),
                    leadingIcon = { SpatialLeadingIcon(R.drawable.ic_spacepro_add) },
                ) {
                    Text(stringResource(
                        if (state.startingQuickAgent) R.string.spacepro_starting_agent_session
                        else R.string.spacepro_new_agent_session,
                    ), style = spatialBodyStyle(), maxLines = 1)
                }
            }
        }

        if (choosingLauncher && target != null) {
            LauncherPicker(target.id, target.displayName, loadLaunchers) { launcher ->
                choosingLauncher = false
                onStartQuickAgent(target.id, launcher)
            }
        } else if (sessions.isEmpty()) {
            LazyColumn(
                modifier = Modifier.weight(1f).fillMaxWidth(),
                contentPadding = PaddingValues(bottom = 72.dp),
                verticalArrangement = Arrangement.spacedBy(SpatialTokens.GapCozy),
            ) {
                item(key = "agents_empty_hero") {
                    Box(
                        modifier = Modifier.fillMaxWidth().padding(vertical = 48.dp),
                        contentAlignment = Alignment.Center,
                    ) {
                        Column(
                            horizontalAlignment = Alignment.CenterHorizontally,
                            verticalArrangement = Arrangement.spacedBy(SpatialTokens.GapMin),
                        ) {
                            val disconnected = live != null && live.connectionState != ConnectionState.Online
                            val message = when {
                                disconnected && livePresentation != null -> livePresentation.statusRes
                                state.agentFilter != AgentQuickFilter.All -> R.string.spacepro_no_agents
                                else -> R.string.spacepro_no_sessions_yet
                            }
                            SessionMark(R.drawable.ic_lucide_messages_square)
                            if (disconnected && livePresentation != null && livePresentation.isCompatibilityBlocked) {
                                Row(
                                    verticalAlignment = Alignment.CenterVertically,
                                    horizontalArrangement = Arrangement.spacedBy(8.dp),
                                ) {
                                    StatusDot(
                                        color = livePresentation.tone.dotColor(palette, PicoTheme.colorScheme),
                                        size = 9.dp,
                                    )
                                    Text(
                                        text = stringResource(message),
                                        style = spatialSubtitleStyle(),
                                        color = palette.cautionText,
                                    )
                                }
                                livePresentation.guidanceRes?.let { guidanceRes ->
                                    Box(
                                        modifier = Modifier
                                            .readingSurface(fill = palette.cautionContainer, radius = SpatialTokens.ControlRadius)
                                            .padding(horizontal = 18.dp, vertical = 12.dp),
                                    ) {
                                        Text(
                                            text = stringResource(guidanceRes),
                                            style = spatialBodyStyle(),
                                            color = PicoTheme.colorScheme.labelPrimary,
                                        )
                                    }
                                }
                            } else {
                                Text(
                                    text = stringResource(message),
                                    style = spatialSubtitleStyle(),
                                    color = PicoTheme.colorScheme.labelPrimary,
                                )
                            }
                            if (disconnected) {
                                Button(onClick = onOpenConnectionSettings, modifier = Modifier.spatialHitTarget()) {
                                    Text(stringResource(R.string.spacepro_settings_connection), maxLines = 1)
                                }
                            } else if (state.agentFilter != AgentQuickFilter.All) {
                                Button(onClick = { onSelectFilter(AgentQuickFilter.All) }, modifier = Modifier.spatialHitTarget()) {
                                    Text(stringResource(R.string.spacepro_all_sessions), maxLines = 1)
                                }
                            }
                        }
                    }
                }
                if (state.agentLifecycle.archivesSupported) {
                    item(key = "empty_archived_agents_header") {
                        SpatialArchivedAgentsHeader(
                            lifecycle = state.agentLifecycle,
                            expanded = archivedExpanded,
                            onToggleExpanded = { archivedExpanded = !archivedExpanded },
                        )
                    }
                    if (archivedExpanded) {
                        if (!state.agentLifecycle.archivesError.isNullOrBlank()) {
                            item(key = "empty_archived_agents_error") {
                                SpatialArchivedAgentsErrorRow(
                                    error = state.agentLifecycle.archivesError,
                                    onRetry = onRefreshArchivedSessions,
                                )
                            }
                        }
                        if (state.agentLifecycle.archivesLoading && archivedForFilter.isEmpty()) {
                            item(key = "empty_archived_agents_loading") {
                                Text(
                                    text = stringResource(R.string.spacepro_agent_archived_loading),
                                    style = spatialMetaStyle(),
                                    color = PicoTheme.colorScheme.labelSecondary,
                                    modifier = Modifier.padding(horizontal = 8.dp, vertical = 4.dp),
                                )
                            }
                        } else if (archivedForFilter.isEmpty() && state.agentLifecycle.archivesError.isNullOrBlank()) {
                            item(key = "empty_archived_agents_empty") {
                                Text(
                                    text = stringResource(R.string.spacepro_agent_archived_empty),
                                    style = spatialMetaStyle(),
                                    color = PicoTheme.colorScheme.labelSecondary,
                                    modifier = Modifier.padding(horizontal = 8.dp, vertical = 4.dp),
                                )
                            }
                        } else if (archivedForFilter.isNotEmpty()) {
                            items(archivedForFilter, key = { "empty-archived:${it.key.path}" }) { archivedSession ->
                                SpatialArchivedAgentRow(
                                    session = archivedSession,
                                    machine = machines[archivedSession.machineId],
                                    busy = state.agentLifecycle.isBusy(archivedSession.key) ||
                                        state.agentLifecycle.isUncertain(
                                            persona.spacepro.state.SpatialAgentLifecycleModel.OP_RESTORE,
                                            archivedSession.key,
                                        ),
                                    onRestore = { onRestoreArchivedSession(archivedSession.key) },
                                )
                            }
                        }
                    }
                }
            }
        } else {
            if (livePresentation?.isCompatibilityBlocked == true) {
                SpatialConnectionWarningBanner(
                    presentation = livePresentation,
                )
            }
            val treeSections = remember(state.agentTree) { SpatialAgentsGrouping.buildSections(state.agentTree) }
            val grouped = remember(state.agentTree) { SpatialAgentsGrouping.shouldGroupByTree(state.agentTree) }
            var collapsedGroups by remember(live?.hubId, state.selectedMachineFilterId, state.agentFilter) {
                mutableStateOf(emptySet<String>())
            }
            val showMachineName = state.selectedMachineFilterId == null && state.agentTree.size > 1
            val waiting = sessions.count { it.foldedState == AgentState.NeedsYou }
            val split = state.agentFilter == AgentQuickFilter.All && waiting in 1 until sessions.size
            LazyColumn(
                modifier = Modifier.weight(1f).fillMaxWidth(),
                contentPadding = PaddingValues(bottom = 72.dp),
                verticalArrangement = Arrangement.spacedBy(SpatialTokens.GapCozy),
            ) {
                if (grouped) {
                    treeSections.forEach { section ->
                        val expanded = section.groupKey !in collapsedGroups
                        item(key = "group:${section.groupKey}") {
                            val toggleExpanded: () -> Unit = {
                                collapsedGroups = if (section.groupKey in collapsedGroups) {
                                    collapsedGroups - section.groupKey
                                } else {
                                    collapsedGroups + section.groupKey
                                }
                            }
                            AgentRepoGroupHeader(
                                section = section,
                                showMachineName = showMachineName,
                                expanded = expanded,
                                toggleExpanded = toggleExpanded,
                            )
                        }
                        if (expanded) {
                            items(section.sessions, key = { session -> session.key.path }) { session ->
                                val machine = machines[session.machineId]
                                AgentSessionRow(
                                    session = session,
                                    machine = machine,
                                    isPinned = state.agentLifecycle.isPinned(session),
                                    isMuted = state.agentLifecycle.isMuted(session),
                                    onOpen = { onInspectSession(session.key) },
                                    onPopOut = { onPopOutSession(session.key) },
                                    onOpenRemoteScreen = machine?.takeIf { it.online && AgentToolbar.Row.remoteScreen }?.let { m -> { onOpenRemoteScreen(m) } },
                                )
                            }
                        }
                    }
                } else {
                    itemsIndexed(sessions, key = { _, session -> session.key.path }) { index, session ->
                        if (split && (index == 0 || index == waiting)) {
                            val label = if (session.foldedState == AgentState.NeedsYou) R.string.spacepro_filter_needs_you
                                else R.string.spacepro_more_sessions
                            Text(
                                stringResource(label),
                                style = spatialMetaStyle(),
                                color = PicoTheme.colorScheme.labelSecondary,
                                modifier = Modifier.padding(horizontal = SpatialTokens.GapCozy, vertical = 4.dp),
                            )
                        }
                        val machine = machines[session.machineId]
                        AgentSessionRow(
                            session = session,
                            machine = machine,
                            isPinned = state.agentLifecycle.isPinned(session),
                            isMuted = state.agentLifecycle.isMuted(session),
                            onOpen = { onInspectSession(session.key) },
                            onPopOut = { onPopOutSession(session.key) },
                            onOpenRemoteScreen = machine?.takeIf { it.online && AgentToolbar.Row.remoteScreen }?.let { m -> { onOpenRemoteScreen(m) } },
                        )
                    }
                }
                if (state.agentLifecycle.archivesSupported) {
                    item(key = "archived_agents_header") {
                        SpatialArchivedAgentsHeader(
                            lifecycle = state.agentLifecycle,
                            expanded = archivedExpanded,
                            onToggleExpanded = { archivedExpanded = !archivedExpanded },
                        )
                    }
                    if (archivedExpanded) {
                        if (!state.agentLifecycle.archivesError.isNullOrBlank()) {
                            item(key = "archived_agents_error") {
                                SpatialArchivedAgentsErrorRow(
                                    error = state.agentLifecycle.archivesError,
                                    onRetry = onRefreshArchivedSessions,
                                )
                            }
                        }
                        if (state.agentLifecycle.archivesLoading && archivedForFilter.isEmpty()) {
                            item(key = "archived_agents_loading") {
                                Text(
                                    text = stringResource(R.string.spacepro_agent_archived_loading),
                                    style = spatialMetaStyle(),
                                    color = PicoTheme.colorScheme.labelSecondary,
                                    modifier = Modifier.padding(horizontal = 8.dp, vertical = 4.dp),
                                )
                            }
                        } else if (archivedForFilter.isEmpty() && state.agentLifecycle.archivesError.isNullOrBlank()) {
                            item(key = "archived_agents_empty") {
                                Text(
                                    text = stringResource(R.string.spacepro_agent_archived_empty),
                                    style = spatialMetaStyle(),
                                    color = PicoTheme.colorScheme.labelSecondary,
                                    modifier = Modifier.padding(horizontal = 8.dp, vertical = 4.dp),
                                )
                            }
                        } else if (archivedForFilter.isNotEmpty()) {
                            items(archivedForFilter, key = { "archived:${it.key.path}" }) { archivedSession ->
                                SpatialArchivedAgentRow(
                                    session = archivedSession,
                                    machine = machines[archivedSession.machineId],
                                    busy = state.agentLifecycle.isBusy(archivedSession.key) ||
                                        state.agentLifecycle.isUncertain(
                                            persona.spacepro.state.SpatialAgentLifecycleModel.OP_RESTORE,
                                            archivedSession.key,
                                        ),
                                    onRestore = { onRestoreArchivedSession(archivedSession.key) },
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
private fun AgentRepoGroupHeader(
    section: AgentTreeSection,
    showMachineName: Boolean,
    expanded: Boolean,
    toggleExpanded: () -> Unit,
) {
    val palette = LocalSpatialPalette.current
    val expandedStateLabel = stringResource(
        if (expanded) R.string.spacepro_state_expanded else R.string.spacepro_state_collapsed,
    )
    Row(
        modifier = Modifier
            .fillMaxWidth()
            .defaultMinSize(minHeight = SpatialTokens.CompactHitMin)
            .clip(RoundedCornerShape(SpatialTokens.ControlRadius))
            .background(palette.readingInset)
            .spatialControlFocus()
            .then(if (palette.isDark) Modifier else Modifier.spatialHoverEffect())
            .semantics { stateDescription = expandedStateLabel }
            .clickable(role = Role.Button, onClick = toggleExpanded)
            .padding(horizontal = 14.dp, vertical = 10.dp),
        verticalAlignment = Alignment.CenterVertically,
        horizontalArrangement = Arrangement.spacedBy(10.dp),
    ) {
        Text(
            text = if (expanded) "▾" else "▸",
            style = spatialMetaStyle(),
            color = palette.secondaryInk,
            maxLines = 1,
        )
        Icon(
            painter = painterResource(R.drawable.ic_spacepro_folder),
            contentDescription = null,
            tint = palette.secondaryInk,
            modifier = Modifier.size(18.dp),
        )
        Text(
            text = section.displayTitle,
            style = spatialBodyStyle().copy(fontWeight = FontWeight.SemiBold),
            color = PicoTheme.colorScheme.labelPrimary,
            maxLines = 1,
            overflow = TextOverflow.Ellipsis,
            modifier = Modifier.weight(1f),
        )
        if (showMachineName && section.machineName.isNotBlank()) {
            Text(
                text = section.machineName,
                style = spatialMetaStyle(),
                color = PicoTheme.colorScheme.labelSecondary,
                maxLines = 1,
                overflow = TextOverflow.Ellipsis,
            )
        }
        if (section.needsYouCount > 0) {
            CountPill(count = section.needsYouCount, accent = palette.needsYouText)
        }
        if (section.workingCount > 0) {
            StatusDot(color = palette.workingDot, size = 7.dp)
        }
        Text(
            text = "${section.sessions.size}",
            style = spatialMetaStyle(),
            color = PicoTheme.colorScheme.labelTertiary,
            maxLines = 1,
        )
    }
}

@Composable
private fun AgentSessionRow(
    session: Session,
    machine: Machine?,
    isPinned: Boolean = false,
    isMuted: Boolean = false,
    onOpen: () -> Unit,
    onPopOut: () -> Unit,
    onOpenRemoteScreen: (() -> Unit)?,
) {
    val palette = LocalSpatialPalette.current
    val stateColor = agentStateColor(session.foldedState)
    Row(
        modifier = Modifier
            .fillMaxWidth()
            .clip(RoundedCornerShape(SpatialTokens.CardRadius))
            .background(palette.cardSurface)
            .spatialControlFocus(SpatialTokens.CardRadius)
            .then(if (palette.isDark) Modifier else Modifier.spatialHoverEffect())
            .clickable(role = Role.Button, onClick = onOpen)
            .padding(horizontal = 16.dp, vertical = 14.dp),
        verticalAlignment = Alignment.CenterVertically,
        horizontalArrangement = Arrangement.spacedBy(14.dp),
    ) {
        SessionMark(R.drawable.ic_lucide_terminal)
        Column(modifier = Modifier.weight(1f), verticalArrangement = Arrangement.spacedBy(4.dp)) {
            Row(
                verticalAlignment = Alignment.CenterVertically,
                horizontalArrangement = Arrangement.spacedBy(8.dp),
            ) {
                Text(
                    session.displayTitle,
                    style = spatialSubtitleStyle(),
                    color = PicoTheme.colorScheme.labelPrimary,
                    maxLines = 1,
                    overflow = TextOverflow.Ellipsis,
                    modifier = Modifier.weight(1f, fill = false),
                )
                if (isPinned) {
                    Text(
                        text = stringResource(R.string.spacepro_agent_pinned_badge),
                        style = spatialMetaStyle().copy(fontWeight = FontWeight.Medium),
                        color = palette.accent,
                        maxLines = 1,
                        modifier = Modifier
                            .clip(RoundedCornerShape(SpatialTokens.PillRadius))
                            .background(palette.accent.copy(alpha = 0.14f))
                            .padding(horizontal = 8.dp, vertical = 2.dp),
                    )
                }
                if (isMuted) {
                    Text(
                        text = stringResource(R.string.spacepro_agent_muted_badge),
                        style = spatialMetaStyle(),
                        color = palette.tertiaryInk,
                        maxLines = 1,
                        modifier = Modifier
                            .clip(RoundedCornerShape(SpatialTokens.PillRadius))
                            .background(palette.controlFill)
                            .padding(horizontal = 8.dp, vertical = 2.dp),
                    )
                }
            }
            val context = listOfNotNull(
                session.agentLabel.takeIf(String::isNotBlank),
                machine?.displayName,
                session.folderName.takeIf(String::isNotBlank),
                session.branch?.takeIf(String::isNotBlank),
            ).distinct().joinToString(" · ")
            if (context.isNotBlank()) {
                Text(context, style = spatialMetaStyle(), color = PicoTheme.colorScheme.labelSecondary,
                    maxLines = 1, overflow = TextOverflow.Ellipsis)
            }
        }
        Row(
            modifier = Modifier
                .clip(RoundedCornerShape(SpatialTokens.PillRadius))
                .background(agentStateDotColor(session.foldedState).copy(alpha = 0.14f))
                .padding(horizontal = 12.dp, vertical = 6.dp),
            verticalAlignment = Alignment.CenterVertically,
            horizontalArrangement = Arrangement.spacedBy(6.dp),
        ) {
            StatusDot(color = agentStateDotColor(session.foldedState), size = 7.dp)
            Text(
                stringResource(agentStateLabelRes(session.foldedState)),
                style = spatialMetaStyle(),
                color = stateColor,
                maxLines = 1,
            )
        }
        if (AgentToolbar.Row.popOut) SpatialSecondaryIconButton(
            onClick = onPopOut,
            modifier = Modifier.spatialCompactHitTarget(),
        ) {
            Icon(
                painter = painterResource(R.drawable.ic_spacepro_popout),
                contentDescription = stringResource(R.string.spacepro_popout_window),
                modifier = Modifier.size(20.dp),
            )
        }
        if (onOpenRemoteScreen != null) {
            SpatialSecondaryIconButton(
                onClick = onOpenRemoteScreen,
                modifier = Modifier.spatialCompactHitTarget(),
            ) {
                Icon(
                    painter = painterResource(R.drawable.ic_spacepro_screen),
                    contentDescription = stringResource(R.string.spacepro_open_remote_screen),
                    modifier = Modifier.size(20.dp),
                )
            }
        }
    }
}

@Composable
private fun LauncherPicker(
    machineId: String,
    machineName: String,
    loadLaunchers: suspend (String) -> List<AgentLauncher>,
    onSelect: (AgentLauncher) -> Unit,
) {
    var launchers by remember(machineId) { mutableStateOf<List<AgentLauncher>?>(null) }
    var failed by remember(machineId) { mutableStateOf(false) }
    var attempt by remember(machineId) { mutableStateOf(0) }

    LaunchedEffect(machineId, attempt) {
        try {
            failed = false
            launchers = null
            launchers = loadLaunchers(machineId).distinctBy { it.name }
        } catch (cancelled: CancellationException) {
            throw cancelled
        } catch (_: Exception) {
            failed = true
        }
    }

    LazyColumn(modifier = Modifier.fillMaxSize()) {
        item {
            Text(stringResource(R.string.spacepro_choose_launcher, machineName), style = spatialSubtitleStyle(),
                modifier = Modifier.padding(vertical = SpatialTokens.GapMin))
        }
        val available = launchers
        when {
            failed -> item {
                Button(onClick = { attempt++ }, modifier = Modifier.spatialHitTarget()) {
                    Text(stringResource(R.string.spacepro_retry_launchers), maxLines = 1)
                }
            }
            available == null || available.isEmpty() -> item {
                Text(stringResource(if (available == null) R.string.spacepro_loading_launchers else R.string.spacepro_no_launchers),
                    style = spatialBodyStyle(), color = PicoTheme.colorScheme.labelSecondary)
            }
            else -> items(available, key = { it.name }) { launcher ->
                Row(
                    modifier = Modifier.fillMaxWidth().clip(RoundedCornerShape(SpatialTokens.ControlRadius))
                        .spatialControlFocus().spatialHoverEffect().clickable(role = Role.Button) { onSelect(launcher) }
                        .padding(SpatialTokens.GapRelaxed),
                    verticalAlignment = Alignment.CenterVertically,
                ) {
                    Text(launcher.title, style = spatialBodyStyle(), modifier = Modifier.weight(1f),
                        maxLines = 1, overflow = TextOverflow.Ellipsis)
                    SpatialLeadingIcon(R.drawable.ic_spacepro_arrow_right, tint = PicoTheme.colorScheme.labelTertiary)
                }
                Divider(modifier = Modifier.fillMaxWidth())
            }
        }
    }
}
