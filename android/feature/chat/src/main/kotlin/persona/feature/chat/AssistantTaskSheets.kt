package persona.feature.chat

import androidx.activity.compose.BackHandler
import androidx.compose.foundation.horizontalScroll
import androidx.compose.foundation.layout.Arrangement
import androidx.compose.foundation.layout.Column
import androidx.compose.foundation.layout.ColumnScope
import androidx.compose.foundation.layout.ExperimentalLayoutApi
import androidx.compose.foundation.layout.FlowRow
import androidx.compose.foundation.layout.Row
import androidx.compose.foundation.layout.Spacer
import androidx.compose.foundation.layout.fillMaxSize
import androidx.compose.foundation.layout.fillMaxWidth
import androidx.compose.foundation.layout.height
import androidx.compose.foundation.layout.padding
import androidx.compose.foundation.rememberScrollState
import androidx.compose.foundation.verticalScroll
import androidx.compose.material3.Text
import androidx.compose.runtime.Composable
import androidx.compose.runtime.LaunchedEffect
import androidx.compose.runtime.getValue
import androidx.compose.runtime.mutableStateOf
import androidx.compose.runtime.remember
import androidx.compose.runtime.setValue
import androidx.compose.ui.Alignment
import androidx.compose.ui.Modifier
import androidx.compose.ui.layout.Layout
import androidx.compose.ui.platform.LocalFocusManager
import androidx.compose.ui.platform.testTag
import androidx.compose.ui.res.stringResource
import androidx.compose.ui.text.style.TextOverflow
import androidx.compose.ui.unit.Constraints
import androidx.compose.ui.unit.Dp
import androidx.lifecycle.compose.collectAsStateWithLifecycle
import kotlinx.coroutines.CancellationException
import kotlinx.coroutines.flow.MutableStateFlow
import persona.core.designsystem.R as DesignR
import persona.core.contracts.AgentState
import persona.core.contracts.CoreText
import persona.core.contracts.PlanTask
import persona.core.contracts.SecondOpinionHash
import persona.core.contracts.Session
import persona.core.contracts.SessionKey
import persona.core.contracts.TaskPlan
import persona.core.contracts.Todo
import persona.core.designsystem.GroupPosition
import persona.core.designsystem.JButton
import persona.core.designsystem.JButtonKind
import persona.core.designsystem.JButtonSize
import persona.core.designsystem.JCard
import persona.core.designsystem.JChip
import persona.core.designsystem.JCodeBlock
import persona.core.designsystem.JDialog
import persona.core.designsystem.JDivider
import persona.core.designsystem.JEmptyState
import persona.core.designsystem.JGroupItem
import persona.core.designsystem.JIconButton
import persona.core.designsystem.JPage
import persona.core.designsystem.JRow
import persona.core.designsystem.JSectionHeader
import persona.core.designsystem.JSheet
import persona.core.designsystem.JStatusDot
import persona.core.designsystem.JTextButton
import persona.core.designsystem.JTextField
import persona.core.designsystem.PersonaTheme
import persona.core.designsystem.Status
import persona.core.designsystem.Tokens
import persona.core.designsystem.icons.PersonaIcons
import persona.core.designsystem.icons.PhIcon
import persona.core.designsystem.icons.PhIcons
import persona.core.designsystem.pagePadding
import persona.core.designsystem.startFailureCodeLine
import persona.core.designsystem.text
import persona.core.domain.answer.askLine
import persona.core.domain.answer.askingLine
import persona.core.domain.answer.waitingCard
import persona.core.domain.tasks.TaskNow
import persona.core.domain.tasks.TaskState
import persona.core.domain.tasks.TasksStore
import persona.core.domain.tasks.belongsToConversation
import persona.core.domain.tasks.indexPendingCards
import persona.core.domain.tasks.isSupervisorHandling
import persona.core.domain.tasks.isRemovable
import persona.core.domain.tasks.orphanedLine
import persona.core.domain.tasks.planTaskOf
import persona.core.domain.tasks.retryLauncher

// A task's detail, the dock's "All" and the plan's "Edit" (iOS TaskSheets.swift / PlanEditSheet; web TaskPanel): what a
// tap on a task opens instead of leaving the conversation for its agent's page.

/** What the assistant's chat has open over the conversation. */
internal sealed interface TaskSheet {
    data class Task(val todoId: String) : TaskSheet
    /** An agent no task stands for (the main conversation's dock, #1113). */
    data class Agent(val key: SessionKey) : TaskSheet
    /** "All": the conversation's tasks by where they are. */
    data object Board : TaskSheet
}

/**
 * Whether a wide window shows this detail as a page pushed into the chat's column instead of a bottom sheet (iOS
 * `DetailPresentation`, #9347): a task's page and an agent's own. A phone keeps every detail a sheet, and "All" stays one
 * at any width, as iOS's board does.
 */
internal fun TaskSheet.pushesOnWide(wide: Boolean): Boolean = wide && this !is TaskSheet.Board

/** The detail [host] has open as a bottom sheet: a phone's presentation of every detail, and "All" on any window. */
@Composable
internal fun AssistantTaskSheets(host: AssistantTaskHost) {
    when (val open = host.sheet.value) {
        is TaskSheet.Task -> TaskDetailSheet(open.todoId, host) { host.sheet.value = null }
        is TaskSheet.Agent -> AgentDetailSheet(open.key, host) { host.sheet.value = null }
        TaskSheet.Board -> TaskBoardSheet(host) { host.sheet.value = null }
        null -> Unit
    }
}

/**
 * The same detail as a page of the chat's own column on a wide window (#9347, iOS `detailPresentation`): its Back is the
 * sheet's Close and the system's Back closes it too. The chat stays composed under it, so Back finds it where it was left.
 */
@Composable
internal fun AssistantTaskPage(open: TaskSheet, host: AssistantTaskHost, onDismiss: () -> Unit) {
    BackHandler(onBack = onDismiss)
    // The page reads; the chat's composer gives up the keyboard and the focus it had under it.
    val focus = LocalFocusManager.current
    LaunchedEffect(open) { focus.clearFocus() }
    when (open) {
        is TaskSheet.Task -> TaskDetailPage(open.todoId, host, onDismiss)
        is TaskSheet.Agent -> AgentDetailPage(open.key, host, onDismiss)
        // "All" is the conversation's tasks as a list: a sheet at any width, as iOS's board is.
        TaskSheet.Board -> Unit
    }
}

/**
 * A task: its mark, title and state, "Remove" while nothing of it runs, and its agents (a switcher when there are several).
 * The agent shows where it runs and what it is on now, with "Open chat" for its whole page and "Say something" to talk to it from
 * here; a task whose agent is still starting, or did not start, says so (with "Retry" / "Remove task").
 */
@Composable
private fun TaskDetailSheet(todoId: String, host: AssistantTaskHost, onDismiss: () -> Unit) {
    val detail = rememberTaskDetail(todoId, host.tasks)
    val todo = detail.todo
    var menu by remember(todoId) { mutableStateOf(false) }
    JSheet(onDismiss, scrollable = true) {
        if (todo == null) {
            TaskMissing(detail)
            return@JSheet
        }
        val pendingCards = remember(host.pending) { indexPendingCards(host.pending) }
        val state = host.tasks.stateOf(todo, host.sessions, host.pending)
        val supervisorHandling = todo.isSupervisorHandling(state, pendingCards)
        Row(verticalAlignment = Alignment.CenterVertically, horizontalArrangement = Arrangement.spacedBy(Tokens.Space.s)) {
            TaskMark(state)
            Column(Modifier.weight(1f)) {
                Text(todo.title, style = PersonaTheme.type.title, color = PersonaTheme.palette.ink, maxLines = 2, overflow = TextOverflow.Ellipsis)
                Text(if (supervisorHandling) stringResource(R.string.chat_tray_supervisor_handling) else taskStateLine(todo, state).text(), style = PersonaTheme.type.caption,
                    color = if (taskStateLineCautions(todo, state)) PersonaTheme.palette.cautionText else PersonaTheme.palette.status(state.status()).text,
                    maxLines = 1, overflow = TextOverflow.Ellipsis)
            }
            if (state.isRemovable) TaskMoreButton { menu = true }
            JIconButton(PhIcons.X, stringResource(R.string.chat_task_detail_close), onDismiss)
        }
        TaskDetail(detail, todo, state, host, onDismiss, onRemove = { menu = true })
    }
    if (menu && todo != null) TaskRemoveConfirmation(todo, host, onDismiss = { menu = false }, onRemoved = onDismiss)
}

/** A task's detail as a page beside the chat (#9347): the sheet's content under a bar with Back and the task's state. */
@Composable
private fun TaskDetailPage(todoId: String, host: AssistantTaskHost, onDismiss: () -> Unit) {
    val detail = rememberTaskDetail(todoId, host.tasks)
    val todo = detail.todo
    val pendingCards = remember(host.pending) { indexPendingCards(host.pending) }
    val state = todo?.let { host.tasks.stateOf(it, host.sessions, host.pending) }
    val supervisorHandling = todo != null && state != null && todo.isSupervisorHandling(state, pendingCards)
    var menu by remember(todoId) { mutableStateOf(false) }
    JPage(
        title = todo?.title ?: stringResource(if (detail.loading) DesignR.string.designsystem_loading
            else if (detail.retry != null) DesignR.string.designsystem_load_failed else R.string.chat_task_detail_gone),
        subtitle = if (todo != null && state != null) {
            if (supervisorHandling) stringResource(R.string.chat_tray_supervisor_handling) else taskStateLine(todo, state).text()
        } else null,
        onBack = onDismiss,
        actions = {
            if (state != null && state.isRemovable) TaskMoreButton { menu = true }
        },
    ) { padding ->
        Column(
            Modifier.fillMaxSize().verticalScroll(rememberScrollState()).padding(horizontal = pagePadding)
                .padding(top = padding.calculateTopPadding() + Tokens.Space.l, bottom = padding.calculateBottomPadding() + Tokens.Space.xl),
        ) {
            if (todo == null || state == null) {
                TaskMissing(detail)
            } else TaskDetail(detail, todo, state, host, onDismiss, onRemove = { menu = true }, gap = Tokens.Space.l)
        }
    }
    if (menu && todo != null) TaskRemoveConfirmation(todo, host, onDismiss = { menu = false }, onRemoved = onDismiss)
}

/**
 * One copy of a task's detail below its head (iOS TaskDetailSheet's content), for the sheet and for the page: the agents it
 * runs on, what it asks of its owner, what its agent last reported, and the agent's summary or why it has none. The sheet
 * stacks them as it always has; the page puts [gap] between them, as a page of its own spaces its parts.
 */
@OptIn(ExperimentalLayoutApi::class)
@Composable
private fun ColumnScope.TaskDetail(
    lookup: TaskDetailLookup, todo: Todo, state: TaskState, host: AssistantTaskHost, onDismiss: () -> Unit,
    onRemove: () -> Unit, gap: Dp = Tokens.Space.flush,
) {
    val busy by host.tasks.busy.collectAsStateWithLifecycle()
    val plans by host.tasks.plans.collectAsStateWithLifecycle()
    val features by (host.tasks.features ?: remember { MutableStateFlow(emptySet<String>()) }).collectAsStateWithLifecycle()
    val failedTask = planTaskOf(todo, plans)
    val instead = if (state == TaskState.Failed) retryLauncher(failedTask, features) else null
    val agents = host.tasks.agentsOf(todo, host.sessions)
    val lead = host.tasks.lead(todo, host.sessions)
    var picked by remember(todo.id) { mutableStateOf<SessionKey?>(null) }
    val shown = agents.firstOrNull { it.key == picked } ?: lead
    if (agents.size > 1) {
        Spacer(Modifier.height(Tokens.Space.m))
        Row(Modifier.horizontalScroll(rememberScrollState()), horizontalArrangement = Arrangement.spacedBy(Tokens.Space.s)) {
            agents.forEach { s ->
                JChip(s.displayTitle.ifBlank { s.agentLabel }, selected = s.key == shown?.key, onClick = { picked = s.key },
                    status = s.agentState.designStatus)
            }
        }
    }
    val sectionGap = if (gap > Tokens.Space.m) gap else Tokens.Space.m
    val lifecyclePrUrl = taskLifecyclePrUrl(todo, host)
    val hasPrimaryDecision = todo.hasOwnerPrimaryAction()
    Column(
        Modifier.fillMaxWidth().padding(top = Tokens.Space.m),
        verticalArrangement = Arrangement.spacedBy(sectionGap),
    ) {
        TaskOwnerDecision(todo, host, prUrl = lifecyclePrUrl)
        TaskLifecycleDetails(todo, host)
        AutoReviewCard(todo)
        LatestReport(todo)
        val failure = todo.startFailure
        val codedFailure = if (failure == null) null else startFailureCodeLine(failedTask?.errorCode, failedTask?.errorArgs)
        var failureDetails by remember(todo.id, failure, failedTask?.errorCode) { mutableStateOf(false) }
        when {
            shown != null -> AgentSummary(shown, host, routeTo = todo.id, onDismiss = onDismiss, hasPrimaryAbove = hasPrimaryDecision)
            failure != null -> JEmptyState(stringResource(R.string.chat_task_detail_failed), codedFailure ?: failure.trim(), icon = PhIcons.WarningCircle, action = {
                Column(horizontalAlignment = Alignment.CenterHorizontally) {
                    if (codedFailure != null) {
                        // Plain words lead; the hub's codes, paths and exit status stay behind the existing disclosure.
                        Column(Modifier.padding(bottom = Tokens.Space.m), verticalArrangement = Arrangement.spacedBy(Tokens.Space.xs)) {
                            JTextButton(
                                stringResource(if (failureDetails) persona.core.designsystem.R.string.designsystem_details_collapse
                                else persona.core.designsystem.R.string.designsystem_details_expand),
                                { failureDetails = !failureDetails },
                                modifier = Modifier.testTag("assistant-task-start-failure-details"),
                            )
                            if (failureDetails) JCodeBlock(failure.trim(), small = true)
                        }
                    }
                    if (state == TaskState.Failed) TaskShellQuestion(
                        todo, failedTask, host.tasks, Modifier.padding(bottom = Tokens.Space.m),
                    )
                    val actions: @Composable () -> Unit = {
                        if (instead != null) JButton(
                            stringResource(persona.core.designsystem.R.string.designsystem_use_launcher_instead, instead),
                            { host.tasks.retryTaskOnLauncher(todo, instead, host.onError) },
                            kind = JButtonKind.Primary,
                            size = JButtonSize.Medium,
                            icon = PersonaIcons.retry,
                            loading = persona.core.domain.tasks.TasksStore.retryKey(todo.id) in busy,
                        )
                        JButton(stringResource(R.string.chat_tasks_retry), { host.tasks.retryTask(todo, host.onError) },
                            kind = JButtonKind.Secondary,
                            size = JButtonSize.Medium, icon = PhIcons.ArrowClockwise,
                            loading = persona.core.domain.tasks.TasksStore.retryKey(todo.id) in busy)
                        JButton(stringResource(R.string.chat_task_detail_remove), onRemove,
                            kind = JButtonKind.Destructive, size = JButtonSize.Medium, icon = PhIcons.Trash)
                    }
                    if (instead == null) Row(horizontalArrangement = Arrangement.spacedBy(Tokens.Space.s)) { actions() }
                    else FlowRow(horizontalArrangement = Arrangement.spacedBy(Tokens.Space.s),
                        verticalArrangement = Arrangement.spacedBy(Tokens.Space.s)) { actions() }
                }
            })
            // Until the detail is in, no agent only means none was listed.
            lookup.loading -> JEmptyState(stringResource(DesignR.string.designsystem_loading), "", icon = PhIcons.ListChecks)
            lookup.retry != null -> JEmptyState(stringResource(DesignR.string.designsystem_load_failed), "", icon = PhIcons.ListChecks,
                action = { JButton(stringResource(DesignR.string.designsystem_retry), onClick = lookup.retry) })
            else -> JEmptyState(stringResource(R.string.chat_task_detail_starting), stringResource(R.string.chat_task_detail_starting_body), icon = PhIcons.GearSix)
        }
    }
}

private data class TaskDetailLookup(val todo: Todo?, val loading: Boolean, val retry: (() -> Unit)?)

@Composable
private fun rememberTaskDetail(todoId: String, tasks: TasksStore): TaskDetailLookup {
    val todos by tasks.todos.collectAsStateWithLifecycle()
    val ready by tasks.todosReady.collectAsStateWithLifecycle()
    val todo = todos.firstOrNull { it.id == todoId }
    var request by remember(tasks, todoId) { mutableStateOf(0) }
    // A listed row can be a summary without its agents: it is read once per revision while it is open.
    val narrow = todo != null && tasks.needsDetail(todo)
    val wanted = todo == null || narrow
    // Only a row the list does not have waits on the list being in; a listed one must not be asked for twice over it.
    val listIn = todo == null && ready
    var settled by remember(tasks, todoId, wanted, todo?.updatedAt, listIn, request) { mutableStateOf(false) }
    var failed by remember(tasks, todoId, wanted, todo?.updatedAt, listIn, request) { mutableStateOf(false) }
    LaunchedEffect(tasks, todoId) { tasks.reloadTodos() }
    LaunchedEffect(tasks, todoId, wanted, todo?.updatedAt, listIn, request) {
        if (!wanted) return@LaunchedEffect
        try {
            val _ = tasks.readTodo(todoId)
        } catch (cancelled: CancellationException) {
            throw cancelled
        } catch (_: Exception) {
            failed = true
        }
        settled = true
    }
    return TaskDetailLookup(todo, loading = wanted && !settled,
        retry = if (failed && wanted) ({ request++ }) else null)
}

/** Feedback for an exact read of a task that was outside the list window. */
@Composable
private fun TaskMissing(detail: TaskDetailLookup) {
    when {
        detail.loading -> JEmptyState(stringResource(DesignR.string.designsystem_loading), "", icon = PhIcons.ListChecks)
        detail.retry != null -> JEmptyState(stringResource(DesignR.string.designsystem_load_failed), "", icon = PhIcons.ListChecks,
            action = { JButton(stringResource(DesignR.string.designsystem_retry), onClick = detail.retry) })
        else -> JEmptyState(stringResource(R.string.chat_task_detail_gone), stringResource(R.string.chat_task_detail_gone_body), icon = PhIcons.ListChecks)
    }
}

/** "More" on a task nothing of it runs any more: the sheet's head and the page's bar, both opening [TaskRemoveConfirmation]. */
@Composable
private fun TaskMoreButton(onClick: () -> Unit) {
    JIconButton(PhIcons.DotsThree, stringResource(R.string.chat_task_detail_more), onClick)
}

/** What a task's own line under its title says (iOS TaskDetailSheet): why nothing of it runs, else its state's word. */
private fun taskStateLine(todo: Todo, state: TaskState): CoreText =
    todo.orphanedLine.takeIf { state != TaskState.NeedsYou } ?: state.label

/** Whether that line is the orphaned reason, which the detail says in the caution tone instead of the state's. */
private fun taskStateLineCautions(todo: Todo, state: TaskState): Boolean =
    state != TaskState.NeedsYou && todo.orphanedLine != null

/** Removing an Assistant task is permanent, including one whose agent never started (#18014). */
@Composable
private fun TaskRemoveConfirmation(todo: Todo, host: AssistantTaskHost, onDismiss: () -> Unit, onRemoved: () -> Unit = {}) {
    JDialog(
        onDismiss = onDismiss,
        title = stringResource(R.string.chat_task_detail_remove),
        text = stringResource(R.string.chat_task_detail_remove_body, todo.title),
        confirm = stringResource(R.string.chat_tasks_remove) to {
            onDismiss()
            host.tasks.removeTask(todo, host.onError)
            onRemoved()
        },
        destructive = true,
    )
}

@Composable
internal fun TaskRemoveButton(todo: Todo, host: AssistantTaskHost, modifier: Modifier = Modifier, icon: PhIcon? = null, enabled: Boolean = true) {
    var asking by remember(todo.id) { mutableStateOf(false) }
    JButton(stringResource(R.string.chat_tasks_remove), { asking = true }, modifier = modifier,
        kind = JButtonKind.Destructive, size = JButtonSize.Small, icon = icon, enabled = enabled)
    if (asking) TaskRemoveConfirmation(todo, host, onDismiss = { asking = false })
}

/** An agent no task stands for, as a task's would show: it is an agent of its own, opened from the Agents page. */
@Composable
private fun AgentDetailSheet(key: SessionKey, host: AssistantTaskHost, onDismiss: () -> Unit) {
    val session = host.sessions.firstOrNull { it.key == key }
    JSheet(onDismiss, scrollable = true) {
        Row(verticalAlignment = Alignment.CenterVertically, horizontalArrangement = Arrangement.spacedBy(Tokens.Space.s)) {
            session?.let { JStatusDot(it.agentState.designStatus) }
            Column(Modifier.weight(1f)) {
                Text(session?.displayTitle ?: stringResource(R.string.chat_task_detail_agent), style = PersonaTheme.type.title, color = PersonaTheme.palette.ink,
                    maxLines = 2, overflow = TextOverflow.Ellipsis)
                Text(stringResource(R.string.chat_task_detail_own_agent), style = PersonaTheme.type.caption, color = PersonaTheme.palette.ink2,
                    maxLines = 1, overflow = TextOverflow.Ellipsis)
            }
            JIconButton(PhIcons.X, stringResource(R.string.chat_task_detail_close), onDismiss)
        }
        Spacer(Modifier.height(Tokens.Space.l))
        AgentDetail(session, host, onDismiss)
    }
}

/** An agent's own detail as a page beside the chat (#9347): the sheet's content under a bar with Back. */
@Composable
private fun AgentDetailPage(key: SessionKey, host: AssistantTaskHost, onDismiss: () -> Unit) {
    val session = host.sessions.firstOrNull { it.key == key }
    JPage(
        title = session?.displayTitle ?: stringResource(R.string.chat_task_detail_agent),
        subtitle = stringResource(R.string.chat_task_detail_own_agent),
        onBack = onDismiss,
    ) { padding ->
        Column(
            Modifier.fillMaxSize().verticalScroll(rememberScrollState()).padding(horizontal = pagePadding)
                .padding(top = padding.calculateTopPadding() + Tokens.Space.l, bottom = padding.calculateBottomPadding() + Tokens.Space.xl),
        ) { AgentDetail(session, host, onDismiss) }
    }
}

/** One copy of an agent's own detail, for the sheet and for the page: where it runs and what it is on, or that it is gone. */
@Composable
private fun AgentDetail(session: Session?, host: AssistantTaskHost, onDismiss: () -> Unit) {
    if (session != null) AgentSummary(session, host, routeTo = null, onDismiss = onDismiss)
    else JEmptyState(stringResource(R.string.chat_task_detail_agent_gone), stringResource(R.string.chat_task_detail_agent_gone_body), icon = PhIcons.Robot)
}

/** Where the agent runs, what it is on now, and the ways on: its whole page, or a word to it from the conversation. */
@Composable
private fun AgentSummary(
    session: Session,
    host: AssistantTaskHost,
    routeTo: String?,
    onDismiss: () -> Unit,
    hasPrimaryAbove: Boolean = false,
) {
    val now = when (session.agentState) {
        AgentState.NeedsYou -> session.askingLine(host.cards[session.key])?.text() ?: stringResource(R.string.chat_tasks_now_needs_you)
        else -> TaskNow.of(session, session.agentState == AgentState.Working)?.text ?: session.lastText?.takeIf(String::isNotBlank)
            ?: stringResource(R.string.chat_tasks_now_quiet)
    }
    val metadata = agentMetadataLine(host.machineName(session.machineId), session.cwd, session.agentLabel)
    val subagents = TaskNow.subagents(session)
    val body: @Composable () -> Unit = {
        Column(
            Modifier.fillMaxWidth().testTag("task-detail-agent-summary"),
            verticalArrangement = Arrangement.spacedBy(Tokens.Space.xs),
        ) {
            Row(
                verticalAlignment = Alignment.CenterVertically,
                horizontalArrangement = Arrangement.spacedBy(Tokens.Space.s),
            ) {
                JStatusDot(session.agentState.designStatus)
                Text(
                    session.displayTitle.ifBlank { session.agentLabel },
                    Modifier.weight(1f),
                    style = PersonaTheme.type.bodyStrong,
                    color = PersonaTheme.palette.ink,
                    maxLines = 1,
                    overflow = TextOverflow.Ellipsis,
                )
            }
            if (metadata.isNotEmpty()) {
                Text(
                    metadata,
                    Modifier.padding(start = Tokens.Space.l).testTag("task-detail-agent-meta"),
                    style = PersonaTheme.type.caption,
                    color = PersonaTheme.palette.ink3,
                    maxLines = 1,
                    overflow = TextOverflow.Ellipsis,
                )
            }
            Text(
                summaryWords(now),
                Modifier.padding(start = Tokens.Space.l).testTag("task-detail-agent-now"),
                style = PersonaTheme.type.callout,
                color = PersonaTheme.palette.ink2,
                maxLines = 4,
                overflow = TextOverflow.Ellipsis,
            )
            if (subagents.isNotEmpty()) {
                Text(
                    stringResource(R.string.chat_tasks_subagents, subagents.joinToString(stringResource(R.string.chat_tasks_list_separator))),
                    Modifier.padding(start = Tokens.Space.l),
                    style = PersonaTheme.type.caption,
                    color = PersonaTheme.palette.ink3,
                )
            }
        }
    }
    Column(verticalArrangement = Arrangement.spacedBy(Tokens.Space.m)) {
        if (hasPrimaryAbove) {
            JDivider()
            body()
        } else {
            JCard(Modifier.fillMaxWidth(), padding = Tokens.Space.l) { body() }
        }
        TaskDetailActionRow(
            openKind = if (hasPrimaryAbove) JButtonKind.Secondary else JButtonKind.Primary,
            equalWhenSideBySide = hasPrimaryAbove,
            openChat = { modifier ->
                JButton(
                    stringResource(R.string.chat_task_detail_open_chat),
                    { onDismiss(); host.onOpen(session.key) },
                    modifier.testTag("task-detail-open-chat"),
                    kind = if (hasPrimaryAbove) JButtonKind.Secondary else JButtonKind.Primary,
                    size = JButtonSize.Medium,
                    icon = PersonaIcons.message,
                )
            },
            say = routeTo?.let { target ->
                { modifier ->
                    JButton(
                        stringResource(R.string.chat_tasks_say),
                        { host.tasks.setRoute(host.conversation, target); onDismiss() },
                        modifier.testTag("task-detail-say"),
                        kind = JButtonKind.Secondary,
                        size = JButtonSize.Medium,
                        icon = PersonaIcons.handToAI,
                    )
                }
            },
        )
    }
}

/**
 * Places Open chat and Message side by side while both labels fit on one line, and stacks them full-width when
 * narrow viewports or large text scales would otherwise truncate a label (DESIGN_SYSTEM.md 1.2 rule 3, 3.7).
 */
@Composable
private fun TaskDetailActionRow(
    openKind: JButtonKind,
    equalWhenSideBySide: Boolean,
    openChat: @Composable (Modifier) -> Unit,
    say: (@Composable (Modifier) -> Unit)?,
) {
    if (say == null) {
        openChat(Modifier.fillMaxWidth())
        return
    }
    val gap = Tokens.Space.s
    Layout(
        content = {
            openChat(Modifier.fillMaxWidth())
            say(Modifier.fillMaxWidth())
        },
        modifier = Modifier.fillMaxWidth().testTag("task-detail-actions-${openKind.name.lowercase()}"),
    ) { measurables, constraints ->
        val maxW = constraints.maxWidth
        val gapPx = gap.roundToPx()
        val w1 = measurables[0].maxIntrinsicWidth(Constraints.Infinity)
        val w2 = measurables[1].maxIntrinsicWidth(Constraints.Infinity)
        val fitsRow = maxW != Constraints.Infinity && w1 + gapPx + w2 <= maxW
        if (fitsRow) {
            val half = ((maxW - gapPx) / 2).coerceAtLeast(0)
            val (firstW, secondW) = when {
                equalWhenSideBySide && w1 <= half && w2 <= half -> half to (maxW - gapPx - half)
                equalWhenSideBySide -> {
                    val extra = (maxW - gapPx - w1 - w2).coerceAtLeast(0)
                    (w1 + extra / 2) to (maxW - gapPx - (w1 + extra / 2))
                }
                else -> (maxW - gapPx - w2).coerceAtLeast(w1) to w2
            }
            val first = measurables[0].measure(Constraints.fixedWidth(firstW))
            val second = measurables[1].measure(Constraints.fixedWidth(secondW))
            val h = maxOf(first.height, second.height)
            layout(maxW, h) {
                first.placeRelative(0, (h - first.height) / 2)
                second.placeRelative(firstW + gapPx, (h - second.height) / 2)
            }
        } else {
            val widthConstraint = if (maxW == Constraints.Infinity) Constraints() else Constraints.fixedWidth(maxW)
            val first = measurables[0].measure(widthConstraint)
            val second = measurables[1].measure(widthConstraint)
            val w = if (maxW == Constraints.Infinity) maxOf(first.width, second.width) else maxW
            layout(w, first.height + gapPx + second.height) {
                first.placeRelative(0, 0)
                second.placeRelative(0, first.height + gapPx)
            }
        }
    }
}

/**
 * Tasks shown in [conversation]'s task board and counted by the tray's "All N" action, matching
 * [persona.core.domain.tasks.assistantEntries] and web `taskInConversation`: the main conversation
 * watches every task; any other conversation watches tasks it originated, currently supervises, or
 * owns as a direction.
 */
internal fun conversationTaskBoardTodos(
    todos: List<Todo>,
    conversation: String,
    main: String?,
): List<Todo> {
    val isMain = !main.isNullOrBlank() && main == conversation
    return todos.filter { it.belongsToConversation(conversation, everyTodo = isMain) }
}

/** "All" (iOS TaskBoardSheet): the conversation's tasks by where they are, then the agents no task stands for. */
@Composable
private fun TaskBoardSheet(host: AssistantTaskHost, onDismiss: () -> Unit) {
    val todos by host.tasks.todos.collectAsStateWithLifecycle()
    val main by host.tasks.mainConversation.collectAsStateWithLifecycle()
    val pendingCards = remember(host.pending) { indexPendingCards(host.pending) }
    val rows = conversationTaskBoardTodos(todos, host.conversation, main)
        .map { it to host.tasks.stateOf(it, host.sessions, host.pending) }
    val agents = host.tasks.agentsOf(host.conversation, host.sessions)
    var removing by remember { mutableStateOf<Todo?>(null) }
    JSheet(onDismiss, title = stringResource(R.string.chat_task_board_title), scrollable = true) {
        if (rows.isEmpty() && agents.isEmpty()) {
            JEmptyState(stringResource(R.string.chat_task_board_empty), stringResource(R.string.chat_task_board_empty_body), icon = PhIcons.ListChecks)
            return@JSheet
        }
        @Composable fun section(title: Int, tasks: List<Pair<Todo, TaskState>>, sessions: List<Session> = emptyList()) {
            val count = tasks.size + sessions.size
            if (count == 0) return
            JSectionHeader(stringResource(title), count = count)
            tasks.forEachIndexed { index, (todo, state) ->
                JGroupItem(GroupPosition.of(index, count)) {
                    val lead = host.tasks.lead(todo, host.sessions, host.pending)
                    val asks = if (state == TaskState.NeedsYou) todo.waitingCard(lead, host.cards)?.askLine()?.text() else null
                    val supervisorLabel = if (todo.isSupervisorHandling(state, pendingCards)) stringResource(R.string.chat_tray_supervisor_handling) else null
                    JRow(todo.title, subtitle = boardSubtitle(todo, state, host, lead, asks, supervisorLabel).ifBlank { supervisorLabel ?: state.label.text() }, leading = { TaskMark(state) },
                        onClick = { host.sheet.value = TaskSheet.Task(todo.id) },
                        onLongClick = if (state.isRemovable) ({ removing = todo }) else null)
                }
            }
            sessions.forEachIndexed { index, s ->
                JGroupItem(GroupPosition.of(tasks.size + index, count)) {
                    JRow(s.displayTitle, subtitle = agentSubtitle(s, host).ifBlank { stringResource(R.string.chat_task_detail_own_agent) },
                        leading = { JStatusDot(s.agentState.designStatus) },
                        onClick = { host.sheet.value = TaskSheet.Agent(s.key) })
                }
            }
        }
        section(R.string.chat_task_board_waiting, rows.filter { it.second == TaskState.NeedsYou || it.second == TaskState.Interrupted },
            agents.filter { it.agentState == AgentState.NeedsYou })
        section(R.string.chat_task_board_working, rows.filter { it.second == TaskState.Working || it.second == TaskState.NotStarted },
            agents.filter { it.agentState != AgentState.NeedsYou })
        section(R.string.chat_task_board_unread, rows.filter { it.second == TaskState.Unread })
        section(R.string.chat_task_board_followup, rows.filter { it.second == TaskState.Followup })
        section(R.string.chat_task_board_done, rows.filter { it.second == TaskState.Done })
        section(R.string.chat_task_board_failed, rows.filter { it.second == TaskState.Failed })
    }
    removing?.let { todo ->
        TaskRemoveConfirmation(todo, host, onDismiss = { removing = null })
    }
}

/** Why the task's agent did not start, if it did not: the task's own error, or its first agent's. */
private val Todo.startFailure: String?
    get() = startError?.takeIf(String::isNotBlank) ?: agents.firstOrNull { !it.startError.isNullOrBlank() }?.startError

/**
 * A task's row in "All" (iOS TaskBoardSheet.subtitle): where it runs, then what its card [asks] while it waits for you,
 * why it did not start, or what it is on now. A waiting task's card comes first: an agent that once failed to start
 * must not hide what the one now waiting asks (as the task card).
 */
private fun boardSubtitle(
    todo: Todo,
    state: TaskState,
    host: AssistantTaskHost,
    lead: Session?,
    asks: String? = null,
    supervisorLabel: String? = null,
): String {
    val after = asks ?: todo.startFailure?.trim() ?: supervisorLabel ?: TaskNow.of(lead, state == TaskState.Working)?.text
    return listOfNotNull(todo.place(host, lead), after).filter(String::isNotBlank).joinToString(" · ")
}

/** An agent's row in "All" (iOS agentSubtitle): computer · folder · agent · its last words. */
private fun agentSubtitle(session: Session, host: AssistantTaskHost): String =
    listOfNotNull(host.machineName(session.machineId), session.folderName, session.agentLabel, plainSummaryText(session.lastText))
        .filter(String::isNotBlank).joinToString(" · ")

/** "Edit" (iOS PlanEditSheet): each task's title, computer, folder, model, permission and first message before it starts. */
@OptIn(ExperimentalLayoutApi::class)
@Composable
internal fun PlanEditSheet(
    plan: TaskPlan,
    host: AssistantTaskHost,
    onDismiss: () -> Unit,
    starting: Boolean = false,
    previewOnly: Boolean = false,
    onStart: (List<PlanTask>) -> Unit,
) {
    var tasks by remember(plan.id) { mutableStateOf(plan.tasks) }
    fun edit(index: Int, change: (PlanTask) -> PlanTask) { tasks = tasks.mapIndexed { i, t -> if (i == index) change(t) else t } }
    // Edits are asked about before a drag, the scrim or back drops them (iOS .sheetCancel(unsaved:)).
    val unsaved = tasks.isNotEmpty() && tasks != plan.tasks
    var askDiscard by remember(plan.id) { mutableStateOf(false) }
    if (askDiscard) JDialog(
        onDismiss = { askDiscard = false }, title = stringResource(R.string.chat_plan_edit_discard_title),
        text = stringResource(R.string.chat_plan_edit_discard_body), destructive = true,
        confirm = stringResource(R.string.chat_plan_edit_discard) to { askDiscard = false; onDismiss() },
        dismiss = stringResource(R.string.chat_plan_edit_keep_editing) to { askDiscard = false },
    )
    JSheet(onDismiss, title = stringResource(R.string.chat_plan_edit_title), dismissible = !unsaved, onBlockedDismiss = { askDiscard = true }) {
        Column(Modifier.weight(1f, fill = false).verticalScroll(rememberScrollState()), verticalArrangement = Arrangement.spacedBy(Tokens.Space.m)) {
            tasks.forEachIndexed { i, task ->
                if (tasks.size > 1) JSectionHeader(stringResource(R.string.chat_plan_edit_task_n, i + 1))
                JTextField(task.title, { v -> edit(i) { it.copy(title = v) } }, Modifier.fillMaxWidth(), label = stringResource(R.string.chat_plan_edit_name),
                    singleLine = true)
                Text(stringResource(R.string.chat_plan_edit_machine), style = PersonaTheme.type.caption, color = PersonaTheme.palette.ink2)
                FlowRow(horizontalArrangement = Arrangement.spacedBy(Tokens.Space.s), verticalArrangement = Arrangement.spacedBy(Tokens.Space.s)) {
                    (host.machines.map { it.id } + task.machine).filter(String::isNotBlank).distinct().forEach { id ->
                        JChip(host.machineName(id), selected = id == task.machine, onClick = { edit(i) { it.copy(machine = id) } }, icon = PhIcons.Laptop)
                    }
                }
                JTextField(task.cwd, { v -> edit(i) { it.copy(cwd = v) } }, Modifier.fillMaxWidth(), label = stringResource(R.string.chat_plan_edit_folder),
                    singleLine = true)
                JTextField(task.model.orEmpty(), { v -> edit(i) { it.copy(model = v) } }, Modifier.fillMaxWidth(),
                    label = stringResource(R.string.chat_plan_edit_model), placeholder = stringResource(R.string.chat_tasks_default_model), singleLine = true)
                Text(stringResource(R.string.chat_plan_edit_permission), style = PersonaTheme.type.caption, color = PersonaTheme.palette.ink2)
                FlowRow(horizontalArrangement = Arrangement.spacedBy(Tokens.Space.s), verticalArrangement = Arrangement.spacedBy(Tokens.Space.s)) {
                    PlanPermissions.forEach { mode ->
                        JChip(permissionLabel(mode), selected = (task.permission ?: "default") == mode, onClick = { edit(i) { it.copy(permission = mode) } })
                    }
                }
                JTextField(task.prompt, { v -> edit(i) { it.copy(prompt = v) } }, Modifier.fillMaxWidth(), label = stringResource(R.string.chat_plan_edit_prompt),
                    minLines = 3, maxLines = 8)
            }
            PlanSecondOpinionSection(
                plan = plan,
                draftTasks = SecondOpinionHash.draftTasksFromPlan(tasks),
                manager = host.manager,
                reviewApi = host.review,
                enabled = !starting,
            )
        }
        Spacer(Modifier.height(Tokens.Space.m))
        JButton(
            stringResource(if (previewOnly) R.string.chat_plan_perm_apply_preview else R.string.chat_tasks_plan_start),
            { onStart(tasks) },
            Modifier.fillMaxWidth(),
            enabled = tasks.all { it.title.isNotBlank() && it.prompt.isNotBlank() },
            loading = starting,
        )
    }
}

/** The permission modes a planned task can start with (iOS PlanEditSheet). */
internal val PlanPermissions = listOf("default", "acceptEdits", "plan", "auto", "bypassPermissions")

/** An agent's state as the design system draws it. */
internal val AgentState.designStatus: Status get() = when (this) {
    AgentState.NeedsYou -> Status.NeedsYou
    AgentState.Unread -> Status.Unread
    AgentState.Working -> Status.Working
    AgentState.Idle -> Status.Idle
    AgentState.Offline -> Status.Offline
    AgentState.Unknown -> Status.Unknown
}
