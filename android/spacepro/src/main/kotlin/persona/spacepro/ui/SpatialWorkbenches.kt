package persona.spacepro.ui

import androidx.compose.foundation.background
import androidx.compose.foundation.layout.Arrangement
import androidx.compose.foundation.layout.Box
import androidx.compose.foundation.layout.Column
import androidx.compose.foundation.layout.Row
import androidx.compose.foundation.layout.defaultMinSize
import androidx.compose.foundation.layout.fillMaxSize
import androidx.compose.foundation.layout.fillMaxWidth
import androidx.compose.foundation.layout.padding
import androidx.compose.foundation.layout.size
import androidx.compose.foundation.shape.RoundedCornerShape
import androidx.compose.runtime.Composable
import androidx.compose.ui.Alignment
import androidx.compose.ui.Modifier
import androidx.compose.ui.draw.clip
import androidx.compose.ui.graphics.Color
import androidx.compose.ui.res.painterResource
import androidx.compose.ui.res.stringResource
import androidx.compose.ui.text.font.FontWeight
import androidx.compose.ui.unit.dp
import com.pico.spatial.ui.design.Button
import com.pico.spatial.ui.design.ButtonDefaults
import com.pico.spatial.ui.design.Icon
import com.pico.spatial.ui.design.PicoTheme
import com.pico.spatial.ui.design.Text
import java.time.Instant
import java.time.ZoneId
import kotlin.math.roundToInt
import persona.core.contracts.AgentState
import persona.core.contracts.Machine
import persona.core.contracts.MetricRange
import persona.core.contracts.SecondOpinionRequest
import persona.core.contracts.Session
import persona.core.contracts.SessionKey
import persona.core.contracts.Todo
import persona.core.contracts.TodoState
import persona.core.contracts.state
import persona.spacepro.R
import persona.spacepro.state.GlanceDue
import persona.spacepro.state.HubParitySnapshot
import persona.spacepro.state.HubWebDestination
import persona.spacepro.state.InboxItemSummary
import persona.spacepro.state.OverviewGlance
import persona.spacepro.state.SpatialUiState
import persona.spacepro.state.WorkspaceMode

/** High-frequency daily destinations rendered natively in Cloud Crystal instead of embedded WebViews. */
val NativeSpatialWorkbenchDestinations: Set<HubWebDestination> = setOf(
    HubWebDestination.Inbox,
    HubWebDestination.Todos,
    HubWebDestination.Machines,
    HubWebDestination.TokenUsage,
    HubWebDestination.Extensions,
    HubWebDestination.Knowledge,
)

enum class InboxWorkbenchFilter { Open, Done, All }

enum class TodosWorkbenchFilter { Open, Waiting, Done }

data class MachineWorkbenchCardModel(
    val machine: Machine,
    val cpuPercent: Int?,
    val memoryPercent: Int?,
    val totalSessions: Int,
    val needsYouCount: Int,
    val workingCount: Int,
)

/**
 * Pure Kotlin projection, filtering, and ordering for native Space Pro workbenches (JVM-testable).
 * Reuses canonical [OverviewGlance] / [TodoState] / [GlanceLoad] rules without inventing new status semantics.
 */
object SpatialWorkbenchModel {
    fun filterInbox(items: List<InboxItemSummary>, filter: InboxWorkbenchFilter): List<InboxItemSummary> {
        val filtered = when (filter) {
            InboxWorkbenchFilter.Open -> items.filterNot { it.done }
            InboxWorkbenchFilter.Done -> items.filter { it.done }
            InboxWorkbenchFilter.All -> items
        }
        return filtered.sortedWith(
            compareBy<InboxItemSummary>(
                { it.done },
                { inboxUrgencyRank(it) },
                { !it.unread },
            ),
        )
    }

    private fun inboxUrgencyRank(item: InboxItemSummary): Int = when (item.linkedProgressState) {
        "waiting_on_you" -> 0
        "stuck" -> 1
        "done_for_review" -> 2
        "working" -> 3
        else -> 4
    }

    fun isTodoWaiting(
        todo: Todo,
        sessionLookup: (SessionKey) -> Session?,
    ): Boolean {
        if (todo.isDone) return false
        return todo.ask != null ||
            todo.decisionReview != null ||
            !todo.startError.isNullOrBlank() ||
            todo.state(sessionLookup) == TodoState.NeedsYou
    }

    fun filterAndSortTodos(
        todos: List<Todo>,
        filter: TodosWorkbenchFilter,
        sessionsByKey: Map<SessionKey, Session>,
        now: Instant = Instant.now(),
        zone: ZoneId = ZoneId.systemDefault(),
    ): List<Todo> {
        val lookup: (SessionKey) -> Session? = { key -> sessionsByKey[key] }
        val filtered = when (filter) {
            TodosWorkbenchFilter.Open -> todos.filterNot { it.isDone }
            TodosWorkbenchFilter.Waiting -> todos.filter { isTodoWaiting(it, lookup) }
            TodosWorkbenchFilter.Done -> todos.filter { it.isDone }
        }
        if (filter == TodosWorkbenchFilter.Done) {
            return filtered.sortedByDescending { it.done?.toEpochMilli() ?: Long.MIN_VALUE }
        }
        val today = now.atZone(zone).toLocalDate()
        return filtered.sortedWith(
            compareBy<Todo>(
                { !isTodoWaiting(it, lookup) },
                { todoDueRank(it, today, zone) },
                { if (it.priority == "high") 0 else 1 },
                { if (it.activeAgents.isNotEmpty()) 0 else 1 },
            ).thenByDescending { it.updated?.toEpochMilli() ?: it.created?.toEpochMilli() ?: 0L },
        )
    }

    private fun todoDueRank(todo: Todo, today: java.time.LocalDate, zone: ZoneId): Int {
        val day = OverviewGlance.dueDay(todo, zone) ?: return 4
        return when (OverviewGlance.dueOf(day, today)) {
            GlanceDue.Overdue -> 0
            GlanceDue.Today -> 1
            GlanceDue.Soon -> 2
            GlanceDue.Later -> 3
        }
    }

    fun buildMachineCards(
        machines: List<Machine>,
        sessions: List<Session>,
        parity: HubParitySnapshot,
        actionableCountBySession: Map<SessionKey, Int> = emptyMap(),
    ): List<MachineWorkbenchCardModel> {
        val agentSessionsByMachine = sessions
            .filter {
                !it.assistant &&
                    !it.archived &&
                    it.sourceKind != persona.spacepro.state.SpatialSessionStreamCoordinator.READ_ONLY_ARCHIVED_STUB_SOURCE_KIND
            }
            .groupBy { it.machineId }
        val deduplicatedMachines = LinkedHashMap<String, Machine>(machines.size)
        for (machine in machines) {
            deduplicatedMachines.putIfAbsent(machine.id, machine)
        }
        return deduplicatedMachines.values.map { machine ->
            val machineSessions = agentSessionsByMachine[machine.id].orEmpty()
            val sample = parity.machineLoads[machine.id]?.takeIf { machine.online }
            val memPercent = if (sample?.memUsed != null && sample.memTotal != null && sample.memTotal!! > 0L) {
                ((sample.memUsed!! * 100.0) / sample.memTotal!!).roundToInt().coerceIn(0, 100)
            } else {
                null
            }
            MachineWorkbenchCardModel(
                machine = machine,
                cpuPercent = sample?.cpu?.roundToInt()?.coerceIn(0, 100),
                memoryPercent = memPercent,
                totalSessions = machineSessions.size,
                needsYouCount = machineSessions.count {
                    it.foldedState == AgentState.NeedsYou || (actionableCountBySession[it.key] ?: 0) > 0
                },
                workingCount = machineSessions.count { it.foldedState == AgentState.Working },
            )
        }.sortedWith(
            compareByDescending<MachineWorkbenchCardModel> { it.machine.online }
                .thenByDescending { it.needsYouCount }
                .thenByDescending { it.workingCount }
                .thenBy { it.machine.displayName.lowercase() },
        )
    }
}

/**
 * Native Cloud Crystal spatial workbench pane for Inbox, To-dos, and Computers.
 * Replaces WebView streaming for daily workflows while preserving a 1-pinch Web View escape hatch when Live.
 * Avoids repeating the `MainCockpitWindow` TitleBar title (zero dual stacked headers).
 */
@Composable
fun SpatialWorkbenchPane(
    destination: HubWebDestination,
    state: SpatialUiState,
    onRefresh: () -> Unit,
    onOpenWebView: () -> Unit,
    onToggleInboxDone: (itemId: String, done: Boolean) -> Unit,
    onCreateTodo: (title: String) -> Unit,
    onToggleTodoDone: (todoId: String, done: Boolean) -> Unit,
    onRetryTodo: (todoId: String) -> Unit,
    onOpenAgentSession: (SessionKey) -> Unit,
    onOpenComputerSessions: (machineId: String) -> Unit,
    onOpenRemoteScreen: (Machine) -> Unit,
    onStartQuickAgentOnMachine: (machineId: String) -> Unit,
    onLoadInboxThread: (itemId: String, feedId: String?) -> Unit = { _, _ -> },
    onReplyInboxItem: (itemId: String, feedId: String?, text: String) -> Unit = { _, _, _ -> },
    onLoadInboxDoneHistory: () -> Unit = {},
    onAnswerTodoAsk: (todoId: String, askedAt: String, optionLabel: String) -> Unit = { _, _, _ -> },
    onStartTodoPlan: (planId: String, todoId: String) -> Unit = { _, _ -> },
    onDismissTodoPlan: (planId: String, todoId: String) -> Unit = { _, _ -> },
    onAcceptTodoDelivery: (todoId: String, askedAt: String) -> Unit = { _, _ -> },
    onRequestSecondOpinion: (targetKey: String, request: SecondOpinionRequest) -> Unit = { _, _ -> },
    terminalPaneCallbacks: TerminalPaneCallbacks = TerminalPaneCallbacks(),
    worktreeCallbacks: WorktreeManagerCallbacks = WorktreeManagerCallbacks(),
    knowledgeCallbacks: KnowledgeWorkbenchCallbacks = KnowledgeWorkbenchCallbacks(),
    extensionsCallbacks: ExtensionsWorkbenchCallbacks = ExtensionsWorkbenchCallbacks(),
    extensionMarketsCallbacks: ExtensionMarketsCallbacks = ExtensionMarketsCallbacks(),
    todosDeepCallbacks: TodosDeepCallbacks = TodosDeepCallbacks(),
    inboxDeepCallbacks: InboxDeepCallbacks = InboxDeepCallbacks(),
    onLoadMachineHistory: (machineId: String, range: MetricRange, expectedHubGen: Long) -> Unit = { _, _, _ -> },
    onAttachHistoryTrend: (machineId: String) -> Long = { 0L },
    onDetachHistoryTrend: (machineId: String, consumerId: Long) -> Unit = { _, _ -> },
    onAttachMachinesWorkbench: () -> Long? = { null },
    onDetachMachinesWorkbench: (attachmentId: Long) -> Unit = {},
    modifier: Modifier = Modifier,
) {
    val canOpenWeb = state.hubWebAccess != null && state.workspaceMode is WorkspaceMode.Live
    val badge = workspaceBadgeMeta(state, destination)
    Column(
        modifier = modifier
            .fillMaxSize()
            .padding(start = 24.dp, end = 24.dp, bottom = 12.dp),
        verticalArrangement = Arrangement.spacedBy(SpatialTokens.GapCozy),
    ) {
        when (destination) {
            HubWebDestination.Inbox -> SpatialInboxWorkbench(
                items = state.hubParity.inboxItems,
                doneHistory = state.inboxDoneHistory,
                doneHistoryLoading = state.inboxDoneHistoryLoading,
                threadsByItemId = state.inboxThreads,
                mutatingIds = state.mutatingInboxIds,
                inboxState = state.inboxWorkbench,
                deepCallbacks = inboxDeepCallbacks,
                hubGeneration = state.machineTelemetry.hubGeneration,
                badge = badge,
                loading = state.hubParity.loading,
                canOpenWeb = canOpenWeb,
                onRefresh = onRefresh,
                onOpenWebView = onOpenWebView,
                onToggleDone = onToggleInboxDone,
                onLoadThread = onLoadInboxThread,
                onReply = onReplyInboxItem,
                onLoadDoneHistory = onLoadInboxDoneHistory,
                modifier = Modifier.weight(1f).fillMaxWidth(),
            )
            HubWebDestination.Todos -> SpatialTodosWorkbench(
                todos = state.hubParity.todos,
                sessions = state.sessions,
                secondOpinions = state.secondOpinions,
                mutatingIds = state.mutatingTodoIds,
                creating = state.creatingTodo,
                todosState = state.todosWorkbench,
                closedCursors = state.hubParity.todoClosedCursors,
                deepCallbacks = todosDeepCallbacks,
                badge = badge,
                loading = state.hubParity.loading,
                canOpenWeb = canOpenWeb,
                onRefresh = onRefresh,
                onOpenWebView = onOpenWebView,
                onCreateTodo = onCreateTodo,
                onToggleDone = onToggleTodoDone,
                onRetryTodo = onRetryTodo,
                onOpenAgentSession = onOpenAgentSession,
                onAnswerTodoAsk = onAnswerTodoAsk,
                onStartTodoPlan = onStartTodoPlan,
                onDismissTodoPlan = onDismissTodoPlan,
                onAcceptTodoDelivery = onAcceptTodoDelivery,
                onRequestSecondOpinion = onRequestSecondOpinion,
                modifier = Modifier.weight(1f).fillMaxWidth(),
            )
            HubWebDestination.Machines -> SpatialMachinesWorkbench(
                state = state,
                badge = badge,
                loading = state.hubParity.loading,
                canOpenWeb = canOpenWeb,
                onRefresh = onRefresh,
                onOpenWebView = onOpenWebView,
                onOpenComputerSessions = onOpenComputerSessions,
                onOpenRemoteScreen = onOpenRemoteScreen,
                onStartQuickAgentOnMachine = onStartQuickAgentOnMachine,
                terminalPaneCallbacks = terminalPaneCallbacks,
                worktreeCallbacks = worktreeCallbacks,
                onLoadMachineHistory = onLoadMachineHistory,
                onAttachHistoryTrend = onAttachHistoryTrend,
                onDetachHistoryTrend = onDetachHistoryTrend,
                onAttachMachinesWorkbench = onAttachMachinesWorkbench,
                onDetachMachinesWorkbench = onDetachMachinesWorkbench,
                modifier = Modifier.weight(1f).fillMaxWidth(),
            )
            HubWebDestination.TokenUsage -> SpatialTokenUsageWorkbench(
                usage = state.hubParity.tokenUsage,
                badge = badge,
                loading = state.hubParity.loading,
                canOpenWeb = canOpenWeb,
                onRefresh = onRefresh,
                onOpenWebView = onOpenWebView,
                modifier = Modifier.weight(1f).fillMaxWidth(),
            )
            HubWebDestination.Extensions -> SpatialExtensionsWorkbench(
                extensions = state.hubParity.extensions,
                subscriptions = state.hubParity.subscriptions,
                extensionsState = state.extensions,
                marketsState = state.extensionMarkets,
                canInstall = state.hubParity.extensionsCanInstall,
                marketsEnabled = state.hubParity.extensionsMarketsEnabled,
                machines = state.machines,
                hubFeatures = state.hubFeatures,
                callbacks = extensionsCallbacks,
                marketsCallbacks = extensionMarketsCallbacks,
                badge = badge,
                loading = state.hubParity.loading,
                canOpenWeb = canOpenWeb,
                onRefresh = onRefresh,
                onOpenWebView = onOpenWebView,
                modifier = Modifier.weight(1f).fillMaxWidth(),
            )
            HubWebDestination.Knowledge -> SpatialKnowledgeWorkbench(
                knowledge = state.knowledge,
                assistantMemory = state.assistantMemory,
                badge = badge,
                canOpenWeb = canOpenWeb,
                callbacks = knowledgeCallbacks,
                onOpenWebView = onOpenWebView,
                modifier = Modifier.weight(1f).fillMaxWidth(),
            )
            else -> Unit
        }
    }
}

@Composable
internal fun WorkbenchActionToolbar(
    badge: String?,
    loading: Boolean,
    canOpenWeb: Boolean,
    onRefresh: () -> Unit,
    onOpenWebView: () -> Unit,
    leading: @Composable () -> Unit = {},
) {
    val palette = LocalSpatialPalette.current
    Row(
        modifier = Modifier.fillMaxWidth(),
        verticalAlignment = Alignment.CenterVertically,
        horizontalArrangement = Arrangement.spacedBy(SpatialTokens.GapCozy),
    ) {
        Box(modifier = Modifier.weight(1f), contentAlignment = Alignment.CenterStart) {
            leading()
        }
        if (!badge.isNullOrBlank()) {
            Text(
                text = badge,
                style = spatialMetaStyle().copy(fontWeight = FontWeight.SemiBold),
                color = palette.needsYouText,
                modifier = Modifier
                    .clip(RoundedCornerShape(SpatialTokens.PillRadius))
                    .background(palette.selectedSurface)
                    .padding(horizontal = 12.dp, vertical = 5.dp),
            )
        }
        SpatialSecondaryIconButton(
            onClick = onRefresh,
            enabled = !loading,
            modifier = Modifier.spatialCompactHitTarget(),
        ) {
            Icon(
                painter = painterResource(R.drawable.ic_spacepro_refresh),
                contentDescription = stringResource(R.string.spacepro_workbench_refresh),
                modifier = Modifier.size(20.dp),
            )
        }
        if (canOpenWeb) {
            Button(
                onClick = onOpenWebView,
                size = ButtonDefaults.Regular,
                modifier = Modifier.spatialCompactHitTarget(),
                colors = ButtonDefaults.buttonColors(
                    containerColor = palette.controlFill,
                    contentColor = palette.primaryInk,
                ),
            ) {
                Text(
                    text = stringResource(R.string.spacepro_workbench_web_view),
                    style = spatialMetaStyle(),
                    maxLines = 1,
                )
            }
        }
    }
}

@Composable
internal fun WorkbenchFilterRow(
    labels: List<Pair<String, Boolean>>,
    onSelectIndex: (Int) -> Unit,
) {
    val palette = LocalSpatialPalette.current
    Row(
        horizontalArrangement = Arrangement.spacedBy(SpatialTokens.GapCozy),
        verticalAlignment = Alignment.CenterVertically,
    ) {
        labels.forEachIndexed { index, (label, selected) ->
            Button(
                onClick = { onSelectIndex(index) },
                size = ButtonDefaults.Regular,
                modifier = Modifier.spatialCompactHitTarget(),
                colors = if (selected) {
                    ButtonDefaults.buttonColors(
                        containerColor = palette.accent,
                        contentColor = Color.White,
                    )
                } else {
                    ButtonDefaults.buttonColors(
                        containerColor = palette.controlFill,
                        contentColor = palette.primaryInk,
                    )
                },
            ) {
                Text(text = label, style = spatialMetaStyle(), maxLines = 1)
            }
        }
    }
}

@Composable
internal fun WorkbenchTag(
    label: String,
    accent: Color,
) {
    val palette = LocalSpatialPalette.current
    Text(
        text = label,
        style = spatialMetaStyle(),
        color = accent,
        maxLines = 1,
        modifier = Modifier
            .clip(RoundedCornerShape(SpatialTokens.PillRadius))
            .background(palette.controlFill)
            .padding(horizontal = 10.dp, vertical = 4.dp),
    )
}

@Composable
internal fun WorkbenchEmptyCard(
    message: String,
) {
    val palette = LocalSpatialPalette.current
    Box(
        modifier = Modifier
            .fillMaxWidth()
            .defaultMinSize(minHeight = 200.dp)
            .readingSurface(fill = palette.readingInset)
            .padding(28.dp),
        contentAlignment = Alignment.Center,
    ) {
        Text(
            text = message,
            style = spatialBodyStyle(),
            color = PicoTheme.colorScheme.labelSecondary,
        )
    }
}
