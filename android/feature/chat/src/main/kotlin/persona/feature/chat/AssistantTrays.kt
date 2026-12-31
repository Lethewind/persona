package persona.feature.chat

import android.content.res.Resources
import androidx.activity.compose.BackHandler
import androidx.compose.foundation.background
import androidx.compose.foundation.clickable
import androidx.compose.foundation.shape.CircleShape
import androidx.compose.foundation.shape.RoundedCornerShape
import androidx.compose.foundation.layout.*
import androidx.compose.foundation.lazy.LazyColumn
import androidx.compose.foundation.lazy.items
import androidx.compose.foundation.relocation.BringIntoViewRequester
import androidx.compose.foundation.relocation.bringIntoViewRequester
import androidx.compose.material3.LocalContentColor
import androidx.compose.material3.Text
import androidx.compose.animation.core.animateDpAsState
import androidx.compose.animation.core.animateFloatAsState
import androidx.compose.foundation.layout.WindowInsets
import androidx.compose.foundation.layout.ime
import androidx.compose.ui.draw.rotate
import androidx.compose.ui.platform.LocalConfiguration
import androidx.compose.ui.platform.LocalDensity
import androidx.compose.runtime.*
import androidx.compose.ui.Alignment
import androidx.compose.ui.layout.Layout
import androidx.compose.ui.layout.MeasurePolicy
import androidx.compose.ui.layout.Placeable
import androidx.compose.ui.layout.layoutId
import androidx.compose.ui.Modifier
import androidx.compose.ui.unit.constrainHeight
import androidx.compose.ui.unit.constrainWidth
import androidx.compose.ui.draw.clip
import androidx.compose.ui.graphics.Color
import androidx.compose.ui.platform.LocalContext
import androidx.compose.ui.platform.LocalResources
import androidx.compose.ui.platform.LocalUriHandler
import androidx.compose.ui.platform.testTag
import androidx.compose.ui.res.pluralStringResource
import androidx.compose.ui.res.stringResource
import androidx.compose.ui.semantics.Role
import androidx.compose.ui.semantics.heading
import androidx.compose.ui.text.font.FontWeight
import androidx.compose.ui.text.style.TextOverflow
import androidx.compose.ui.semantics.ProgressBarRangeInfo
import androidx.compose.ui.semantics.contentDescription
import androidx.compose.ui.semantics.progressBarRangeInfo
import androidx.compose.ui.semantics.semantics
import androidx.compose.ui.semantics.stateDescription
import androidx.compose.ui.unit.Dp
import androidx.compose.ui.unit.dp
import androidx.lifecycle.compose.collectAsStateWithLifecycle
import androidx.lifecycle.compose.LocalLifecycleOwner
import androidx.lifecycle.Lifecycle
import androidx.lifecycle.repeatOnLifecycle
import java.time.Instant
import java.time.format.DateTimeFormatter
import java.time.format.FormatStyle
import java.time.ZoneId
import java.util.Locale
import persona.core.contracts.*
import persona.core.contracts.api.AssistantInboxDraft
import persona.core.contracts.api.hubCodedFailure
import persona.core.designsystem.*
import persona.core.designsystem.icons.PersonaIcons
import persona.core.designsystem.icons.PhIcons
import persona.core.domain.answer.*
import persona.core.domain.tasks.BackgroundWork
import persona.core.domain.tasks.AcceptVerificationsBatch
import persona.core.domain.tasks.acceptAllVerificationsBatchForTasks
import persona.core.domain.tasks.FinishedEntry
import persona.core.domain.tasks.HoldUnblock
import persona.core.domain.tasks.hold
import persona.core.domain.tasks.TriageStatus
import persona.core.domain.tasks.NeedsYouEntry
import persona.core.domain.tasks.NeedsYouGroup
import persona.core.domain.tasks.PassedUpFrom
import persona.core.domain.tasks.TrayDraft
import persona.core.domain.tasks.trayNeedsYou
import persona.core.domain.tasks.RunningEntry
import persona.core.domain.tasks.TaskState
import persona.core.domain.tasks.Interruption
import persona.core.domain.tasks.isBlockedDecision
import persona.core.domain.tasks.effectiveDoneAt
import persona.core.domain.tasks.isClosedForHistory
import persona.core.domain.tasks.notDoneReason
import persona.core.domain.tasks.orphanedLine
import persona.core.domain.tasks.planTaskOf
import persona.core.domain.tasks.reviewState
import persona.core.domain.tasks.retryLauncher
import persona.core.domain.tasks.TasksStore
import persona.core.domain.tasks.assistantEntries
import persona.core.domain.tasks.finishedSummary
import persona.core.domain.tasks.showsJustFinished
import persona.core.domain.tasks.triage
import persona.core.domain.tasks.triageStatus
import persona.core.domain.tasks.withTrayRunning
import kotlinx.coroutines.CancellationException
import kotlinx.coroutines.flow.MutableStateFlow
import kotlinx.coroutines.launch
import persona.core.domain.tasks.HeldPushItem
import persona.core.domain.tasks.HeldPushDestination
import persona.core.domain.tasks.heldPushDestination
import kotlinx.coroutines.delay
import persona.core.domain.sort.canApprove
import persona.core.domain.sort.botCardName

/** The entries above the Assistant's composer (#3387): Needs you, everything urgently waiting on the user; In progress,
 *  everything running that does not; To verify (#50389), completed tasks waiting for optional owner verification
 *  (`user_check`); each thing in one of them only (`persona.core.domain.tasks.assistantEntries`).
 *  Finished (#10922) lists what the conversation handed out that finished in the last 24 hours, seen or not, while it has
 *  rows or its tray is open; Held pushes is the main conversation's, with low-distraction mode on. */
internal enum class AssistantTray { NeedsYou, Running, Verify, Parked, Finished, HeldPushes }

@Stable
internal class AssistantTrayState {
    var expanded by mutableStateOf<AssistantTray?>(null)
    internal var entryAutoOpenHandled by mutableStateOf(false)
    fun toggle(tray: AssistantTray) { expanded = tray.takeUnless { expanded == tray } }
}

/** Whether entering Main chat should auto-open the Needs you tray (#17100): off by default, once per entry. */
internal fun shouldAutoOpenNeedsYou(
    isMain: Boolean,
    autoOpenEnabled: Boolean,
    handled: Boolean,
    expanded: AssistantTray?,
    needsCount: Int,
): Boolean = isMain && autoOpenEnabled && !handled && expanded == null && needsCount > 0

@Composable
private fun NeedsYouAutoOpenEffect(isMain: Boolean, state: AssistantTrayState, needsCount: Int) {
    val autoOpen = LocalAppStyleStore.current?.needsYouAutoOpen?.collectAsStateWithLifecycle()?.value ?: false
    val latestAutoOpen by rememberUpdatedState(autoOpen)
    val latestNeedsCount by rememberUpdatedState(needsCount)
    LaunchedEffect(isMain) {
        if (!isMain || state.entryAutoOpenHandled) return@LaunchedEffect
        if (shouldAutoOpenNeedsYou(true, latestAutoOpen, false, state.expanded, latestNeedsCount)) {
            state.expanded = AssistantTray.NeedsYou
        }
        state.entryAutoOpenHandled = true
    }
}

/**
 * What a row calls the one who asks: a bot's by its card alone ([botCardName]), any other as [listed]. With no name at all it says
 * what is asked. A title the hub keeps off a bot's card is not looked for elsewhere.
 */
private fun Interaction.trayTitle(asker: Session?, listed: () -> String?): String =
    (botCardName(asker) ?: listed())?.takeIf(String::isNotBlank) ?: headline.shown

/** Only policy-valid one-shot approvals are eligible; drafts, field-bearing, and sender-choice permissions never are. */
internal fun trayApproval(request: Interaction, session: Session?): Resolution? {
    if (session?.canApprove != true || request.blocksQuickAllow || request.isTerminalOnly) return null
    val action = when (request.kind) {
        "permission" -> AnswerAction.Allow
        "plan" -> AnswerAction.ApproveEdits
        else -> return null
    }
    return AnswerBuilder.build(request, action, AnswerDraft(), AnswerContext()).resolution
}

internal data class TrayProgress(val id: String, val title: String, val todo: Todo? = null,
    val plan: TaskPlan? = null, val done: Boolean = false, val blocked: Boolean = false, val cancelled: Boolean = false,
    val text: String? = null, val completed: Int? = null, val total: Int? = null, val at: String? = null, val pr: String? = null,
    /** Why the stopped task is not done, from the hub's completion check (#3180): its row reads "Stopped, not done yet · …"
     *  in place of [text]; "" with no reason, null when there is nothing to say. */
    val whyNotDone: String? = null,
    /** "Nobody is working on this · closed after an error" (#3618): the hub found the open task orphaned; in place of
     *  [text] and [whyNotDone], unless an agent or the owner's ask says what it waits for. */
    val orphaned: persona.core.contracts.CoreText? = null,
    /** Open, waiting on nobody, and none of its agents works (unread or seen, #3576): the row says Stopped, not In progress,
     *  and draws only a counted bar. Back to In progress once one of them works again. */
    val stopped: Boolean = false,
    val placementWait: String? = null)

/** Prefer an explicit supervisor report, then the agent's counted plan; do not estimate progress from status. */
internal fun trayProgress(todos: List<Todo>, plans: List<TaskPlan>, host: AssistantTaskHost,
    feed: List<FeedItem> = emptyList(), projected: List<AssistantTaskCard> = emptyList(), everyTodo: Boolean = false,
    requests: List<Interaction> = host.pending): List<TrayProgress> {
    // the main conversation watches every task (docs/assistant/unified-entry.md); any other watches tasks it originated or supervises (#28499)
    val own = { todo: Todo -> everyTodo || todo.origin == host.conversation || todo.supervision?.supervisor == host.conversation }
    val todosById = todos.associateBy { it.id }
    val sessionsByKey = host.sessions.associateBy { it.key }
    val bound = plans.flatMap { plan -> plan.tasks.mapIndexedNotNull { index, task ->
        task.todoId?.takeIf { id -> todosById[id]?.planId?.let { it == plan.id } != false }
            ?.let { it to "plan:${plan.id}:$index" }
    } }.toMap()
    val placementWaits = plans.filter { it.state == "started" }.flatMap { plan ->
        plan.tasks.mapNotNull { task ->
            val todo = todosById[task.todoId] ?: return@mapNotNull null
            val reason = task.placementWait ?: return@mapNotNull null
            if (todo.isClosedForHistory { sessionsByKey[it] } || todo.planId?.let { it != plan.id } == true) null else todo.id to reason
        }
    }.toMap()
    val ownTodos = todos.filter(own)
    val rows = ownTodos.map { todo ->
        val agents = host.tasks.agentsOf(todo, sessionsByKey)
        val lead = host.tasks.leadOfAgents(agents, requests)
        val state = host.tasks.stateOfAgents(todo, agents, requests)
        val report = todo.supervision?.progress
        val plan = lead?.plan
        val reportAt = parseTime(report?.at)
        val planAt = parseTime(plan?.at)
        val reportIsCurrent = planAt == null || (reportAt != null && !reportAt.isBefore(planAt))
        val countedReport = report?.takeIf { reportIsCurrent && it.steps > 0 && it.step in 0..it.steps }
        val countedPlan = plan?.takeIf { it.total > 0 && it.done in 0..it.total }
        val cancelled = todo.isDone && (todo.cancelledAt != null || todo.doneBy == "cancelled" || todo.supervision?.state == "cancelled")
        val done = todo.ask == null && todo.effectiveDoneAt { sessionsByKey[it] } != null && !cancelled && state != TaskState.Failed
        val completedText = todo.supervision?.reviews?.lastOrNull()?.note?.takeIf(String::isNotBlank)
            ?: todo.doneReason?.takeIf(String::isNotBlank) ?: lead?.lastText?.takeIf(String::isNotBlank)
        // stopped and not done: the hub's check says why; an owner's ask or an agent waiting for the user says more
        val whyNotDone = todo.notDoneReason.takeUnless { done || cancelled || todo.ask != null || state == TaskState.Working || state == TaskState.NeedsYou }
        val blocked = !cancelled && (todo.ask != null || state in setOf(TaskState.NeedsYou, TaskState.Interrupted, TaskState.Failed) || todo.supervision?.state == "needs_user")
        TrayProgress(bound[todo.id] ?: "todo:${todo.id}", todo.title, todo = todo,
            done = done, cancelled = cancelled, blocked = blocked, placementWait = placementWaits[todo.id],
            stopped = !done && !cancelled && !blocked && (state == TaskState.Unread || state == TaskState.Followup),
            text = if (done || cancelled) completedText else todo.ask?.verdict
                ?: report?.takeIf { reportIsCurrent }?.rowText?.takeIf(String::isNotBlank)
                ?: todo.startError?.takeIf { state == TaskState.Failed && it.isNotBlank() }
                ?: lead?.attentionReason?.takeIf(String::isNotBlank),
            completed = countedReport?.step ?: countedPlan?.done, total = countedReport?.steps ?: countedPlan?.total,
            at = report?.at?.takeIf { reportIsCurrent } ?: plan?.at ?: todo.updatedAt,
            pr = todo.prUrl?.takeIf(String::isNotBlank), whyNotDone = whyNotDone,
            orphaned = todo.orphanedLine.takeUnless { done || cancelled || todo.ask != null || state == TaskState.NeedsYou })
    }
    val pending = plans.filter { it.conversation == host.conversation && it.isPendingStart }.flatMap { plan ->
        plan.tasks.mapIndexedNotNull { index, task ->
            if (plan.state == "started" && task.permissionDeferred != true) null
            else if (task.todoId != null && task.todoId in todosById) null
            else TrayProgress("plan:${plan.id}:$index", task.title, plan = plan, text = task.why, blocked = task.error != null)
        }
    }
    val fallback = (pending + rows).distinctBy { it.id }
    val merged = persona.core.domain.tasks.AssistantTaskCards.merge(feed,
        plans.filter { it.conversation == host.conversation }.associateBy { it.id },
        ownTodos, projected)
    val byTodo = rows.associateBy { it.todo?.id }
    val byId = fallback.associateBy { it.id }
    val authoritative = merged.filter { card ->
        card.todo?.planId?.let { it == card.identity.planId } != false
    }.groupBy { it.identity.todoId?.let { id -> "todo:$id" } ?: it.identity.id }.values.map { cards ->
        cards.maxBy { parseTime(it.identity.updatedAt) ?: java.time.Instant.MIN }
    }.map { card ->
        val row = byTodo[card.todo?.id] ?: byId[card.identity.id]
            ?: TrayProgress(card.identity.id, card.plan?.tasks?.getOrNull(card.identity.index ?: -1)?.title.orEmpty(),
                todo = card.todo, plan = card.plan)
        val receipt = card.receipt
        val report = card.report
        val latestSummary = report?.field("summary") ?: receipt?.field("summary")
        val pr = report?.field("pr") ?: receipt?.field("pr")
        val acceptedText = card.todo?.supervision?.reviews?.lastOrNull { it.verdict == "accepted" }?.note?.takeIf(String::isNotBlank)
            ?: card.todo?.doneReason?.takeIf(String::isNotBlank)
        val completed = card.todo?.ask == null && (row.done || (card.todo == null && card.identity.state == "accepted"))
        val cancelled = row.cancelled || (card.todo == null && card.identity.state == "cancelled")
        row.copy(id = card.identity.id,
            done = completed && !cancelled, cancelled = cancelled,
            blocked = !cancelled && (row.blocked || (card.todo == null && card.identity.state in setOf("needs_user", "needs_you", "blocked", "failed", "interrupted"))),
            text = if (completed || cancelled) latestSummary ?: (if (row.done || row.cancelled) row.text else acceptedText) else row.text ?: latestSummary,
            whyNotDone = row.whyNotDone.takeUnless { completed || cancelled },
            orphaned = row.orphaned.takeUnless { completed || cancelled },
            pr = row.pr ?: pr,
            at = listOfNotNull(card.identity.updatedAt, row.at).maxByOrNull { parseTime(it) ?: java.time.Instant.MIN })
            .let { it.copy(stopped = it.stopped && !it.done && !it.cancelled && !it.blocked) }
    }
    val known = authoritative.map { it.todo?.id }.filterNotNull().toSet()
    val identities = authoritative.map { it.id }.toSet()
    return (authoritative + fallback.filter { it.id !in identities && (it.todo == null || it.todo.id !in known) })
        .distinctBy { it.id }.sortedBy { it.done || it.cancelled }
}

/**
 * Maximum scrollable list height for an expanded [AssistantTrays] panel: bounded by [AssistantTrayTokens.maximumHeight],
 * [AssistantTrayTokens.maximumHeightFraction] of [page], and the vertical room left after [header], [bottomInset],
 * conversation [floor], and [occupied] (everything else in the footer: tray entry capsules, card padding/spacing,
 * route chip, pending cards, queue strip, and composer with attachments, chips, and toolbar).
 */
internal fun assistantTrayMaxHeight(
    page: Dp,
    header: Dp = Tokens.Space.flush,
    occupied: Dp = Tokens.Space.flush,
    bottomInset: Dp = Tokens.Space.flush,
    floor: Dp = Tokens.Space.flush,
    maximum: Dp = AssistantTrayTokens.maximumHeight,
): Dp {
    val share = (page * AssistantTrayTokens.maximumHeightFraction).coerceAtLeast(Tokens.Space.flush)
    val room = (page - header - bottomInset - occupied - floor).coerceAtLeast(Tokens.Space.flush)
    return minOf(share, maximum, room)
}

private object AssistantTrayCardSlot

private data class AssistantTrayDimensions(
    val modifier: Modifier,
    val horizontalPadding: Dp,
    val expandedTopPadding: Dp,
    val collapsedTopPadding: Dp,
    val bottomPadding: Dp,
    val verticalGap: Dp,
    val cardPadding: Dp,
    val minimumListHeight: Dp,
    val screenHeight: Dp,
)

/** Real task/session/interaction projections, with one bounded panel above its permanent two-entry bar. [requests] are
 *  the cards this screen may show: the conversation's own, and its tasks' and Agents' (each goes to its task's or Agent's
 *  row; one that belongs to neither is not this conversation's). */
@Composable
internal fun AssistantTrays(host: AssistantTaskHost, state: AssistantTrayState,
    requests: List<Interaction>, inbox: List<AssistantInboxDraft>,
    maximumHeight: () -> Dp, busy: Boolean, enabled: Boolean,
    onApprove: (List<Pair<Interaction, Resolution>>) -> Unit, onReview: (Interaction) -> Unit,
    onSend: (TrayDraft) -> Unit,
    modifier: Modifier = Modifier,
    backgroundRecords: Boolean = false, onBackground: (() -> Unit)? = null,
    onPlan: (TaskPlan) -> Unit = {},
    /** Whose cards, once passed up to the owner, are listed with this conversation's own. */
    passedUpFrom: PassedUpFrom = PassedUpFrom(),
    /** The main conversation folds background rounds (#4314): Needs you groups its rows by supervising conversation. */
    groupByOrigin: Boolean = false,
    /** To Decide shares the footer bar but keeps its card count separate from the tray's rows. */
    leading: (@Composable () -> Unit)? = null,
    /**
     * Optional dynamic cap for the expanded panel's scrollable list height given the tray's own measured non-list
     * vertical chrome (capsule bar, [under], outer spacing, and card vertical padding). Read in layout measurement so
     * keyboard frames never trigger recomposition.
     */
    maximumHeightForChrome: ((Dp) -> Dp)? = null,
    /**
     * Under the entries: the pill while the conversation's model operates a Mac. iOS puts it after them in their row
     * (`AssistantActionBar`); beside Android's two entries a phone leaves it too little room for its words.
     */
    under: (@Composable () -> Unit)? = null) {
    val todos by host.tasks.todos.collectAsStateWithLifecycle()
    val plans by host.tasks.plans.collectAsStateWithLifecycle()
    val feeds by host.tasks.feeds.collectAsStateWithLifecycle()
    val later by host.tasks.later.collectAsStateWithLifecycle()
    val main by host.tasks.mainConversation.collectAsStateWithLifecycle()
    val taskBusy by host.tasks.busy.collectAsStateWithLifecycle()
    val awaitingRecheck by host.tasks.awaitingAcceptanceRecheck.collectAsStateWithLifecycle()
    val taskCards by host.tasks.taskCards.collectAsStateWithLifecycle()
    val trays by host.tasks.trays.collectAsStateWithLifecycle()
    val hubTray = trays[host.conversation]
    val features by (host.tasks.features ?: remember { kotlinx.coroutines.flow.MutableStateFlow(emptySet<String>()) }).collectAsStateWithLifecycle()
    val hierarchy = "sessions_hierarchy" in features
    val lnModeEnabled by host.tasks.lnModeEnabled.collectAsStateWithLifecycle()
    val heldGroups by host.tasks.heldPushes.collectAsStateWithLifecycle()
    val heldLoading by host.tasks.heldPushesLoading.collectAsStateWithLifecycle()
    val heldFailed by host.tasks.heldPushesFailed.collectAsStateWithLifecycle()
    val feed = feeds[host.conversation].orEmpty()
    val showHeldEntry = main != null && main == host.conversation && lnModeEnabled == true
    var p2Open by remember { mutableStateOf(false) }
    val runningTrayState = rememberRunningTrayUiState()
    val parkedTrayState = remember { ParkedTrayUiState() }
    val lifecycleOwner = LocalLifecycleOwner.current
    LaunchedEffect(main, host.conversation, lifecycleOwner) {
        if (main == host.conversation && main != null) {
            lifecycleOwner.repeatOnLifecycle(Lifecycle.State.RESUMED) {
                while (true) {
                    host.tasks.refreshPushIntercepts()
                    delay(60_000)
                }
            }
        }
    }
    LaunchedEffect(showHeldEntry, state.expanded) {
        if (!showHeldEntry && state.expanded == AssistantTray.HeldPushes) state.expanded = null
        if (state.expanded != AssistantTray.HeldPushes) p2Open = false
    }
    val everyTodo = !main.isNullOrBlank() && main == host.conversation
    val conversationTaskCards = taskCards[host.conversation].orEmpty()
    val progress = remember(todos, plans, host.conversation, host.sessions, host.tasks, feed, conversationTaskCards, everyTodo, requests) {
        trayProgress(todos, plans.values.toList(), host, feed, conversationTaskCards, everyTodo = everyTodo, requests = requests)
    }
    val progressByTodo = remember(progress) {
        progress.mapNotNull { row -> row.todo?.let { it.id to row } }.toMap()
    }
    val bySession = remember(host.sessions) { host.sessions.associateBy { it.key } }
    val context = LocalContext.current
    val resources = LocalResources.current
    val feedback = LocalAppFeedback.current
    val rolesOn = host.collaborationRolesEnabled
    val pipelineDock = rememberAssistantPipelineDockState(
        rolesOn = rolesOn,
        conversation = host.conversation,
        everyTodo = everyTodo,
        manager = host.manager?.takeIf(String::isNotBlank),
        todos = todos,
        bySession = bySession,
        conversationTaskCards = conversationTaskCards,
        feed = feed,
        plans = plans,
        trayExpanded = state.expanded != null,
        resources = resources,
    )
    val pipelineItems = pipelineDock.items
    val pipelineActiveCount = pipelineDock.activeCount
    val pipelineNeedsCount = pipelineDock.needsCount
    val finishedStore = remember(context) { FinishedClearedStore(context) }
    var finishedRevision by remember(finishedStore) { mutableIntStateOf(0) }
    DisposableEffect(finishedStore) {
        val unregister = finishedStore.observe { finishedRevision++ }
        onDispose { unregister() }
    }
    val cleared = remember(finishedStore, finishedRevision) { finishedStore.read() }
    fun clearFinished(completions: Map<String, Long>, message: String) {
        finishedStore.clear(completions)
        feedback?.notice(message, FeedbackAction(resources.getString(R.string.chat_tray_finished_undo)) {
            finishedStore.undo(completions)
        })
    }
    val restores = remember(context) { TodoRestores(context) }
    var restoredMap by remember(restores) { mutableStateOf(restores.read()) }
    DisposableEffect(restores) {
        val unregister = restores.observe { restoredMap = it }
        onDispose { unregister() }
    }
    val scope = rememberCoroutineScope()
    // a minute's tick moves tasks across the 48 h shelving line, and a usage limit across its grace, while nothing else changes
    var nowMs by remember { mutableLongStateOf(System.currentTimeMillis()) }
    LaunchedEffect(Unit) { while (true) { delay(60_000); nowMs = System.currentTimeMillis() } }
    val visibleFeed = remember(feed, later) { feed.filterNot { it.id in later } }
    val ownEntries = remember(host.conversation, main, todos, host.sessions, requests, plans, visibleFeed, nowMs, restoredMap, hierarchy) {
        val clock = maxOf(nowMs, System.currentTimeMillis())
        assistantEntries(host.conversation, main, todos, host.sessions, requests, plans.values, visibleFeed, clock, restoredMap, hierarchy)
    }
    val trayApplied = remember(ownEntries, hubTray, todos) {
        withTrayRunning(ownEntries, hubTray, todos)
    }
    val entries = remember(trayApplied.entries, cleared) {
        val all = trayApplied.entries
        if (cleared.isEmpty()) all else all.copy(finished = all.finished.filterNot { entry ->
            cleared[entry.todo.id]?.let { it >= entry.at } == true
        })
    }
    val seen = remember(entries.finished) {
        entries.finished.filterNot { it.fresh }.associate { it.todo.id to it.at }
    }
    val runningProjection = rememberRunningTrayProjection(
        entries = entries,
        todos = todos,
        plans = plans.values,
        requests = requests,
        bySession = bySession,
        nowMs = nowMs,
        serverRunningCount = trayApplied.runningCount,
        uncountedKeys = trayApplied.uncountedKeys,
    )
    // "Later" is only a local, card-scoped choice; it never hides a newer draft for the same source item.
    // The rows, their order and their count come from the shared projection the home-screen widget reads too (#23995).
    val needs = remember(entries, requests, inbox, host.conversation, groupByOrigin, main, passedUpFrom) {
        trayNeedsYou(
            host.conversation, entries, requests, inbox, groupByOrigin,
            includeSessionlessOwnerCards = main == host.conversation, passedUpFrom = passedUpFrom,
        )
    }
    val own = needs.own
    val asking = needs.asking
    val plansWaiting = needs.plans
    val deciding = needs.deciding
    val drafts = needs.drafts
    val needsCount = needs.count
    val needsGroups = needs.groups
    val shownRequests = remember(own, asking) {
        own + asking.flatMap { (it as? NeedsYouEntry.Task)?.asks ?: (it as NeedsYouEntry.Agent).asks }
    }
    val approvals = remember(shownRequests, bySession) {
        shownRequests.mapNotNull { r -> trayApproval(r, bySession[GroupKeys.rawKey(r.sessionKey)])?.let { r to it } }
    }
    val acceptVerificationsUi = remember(host.conversation) { AcceptVerificationsUiState() }
    val acceptingVerifications = TasksStore.acceptVerificationsKey(host.conversation) in taskBusy
    val verificationBatch = remember(host.conversation, main, entries.verify, awaitingRecheck) {
        acceptAllVerificationsBatchForTasks(host.conversation, main, entries.verify, awaitingRecheck.keys)
    }
    val displayAcceptBatch = acceptVerificationsUi.activeBatch?.takeIf { acceptingVerifications } ?: verificationBatch
    val standalone = remember(host.conversation, main, host.sessions, todos, hierarchy) {
        persona.core.domain.tasks.dockAgents(host.conversation, main, host.sessions, todos, hierarchy)
    }
    val boardCount = remember(todos, host.conversation, main, standalone.size) {
        conversationTaskBoardTodos(todos, host.conversation, main).size + standalone.size
    }
    // Every style folds tasks idle for 48h into one quiet shortcut line under In progress (iOS `shelvedLine`, #4339 C18).
    val shelvedLine = true
    NeedsYouAutoOpenEffect(everyTodo, state, needsCount)
    // the tray closes once its last thing is handled; tapped while empty it still opens "All caught up"
    LaunchedEffect(needsCount) { if (needsCount == 0 && state.expanded == AssistantTray.NeedsYou) state.expanded = null }
    BackHandler(state.expanded != null || pipelineDock.open) {
        if (pipelineDock.open) pipelineDock.open = false else state.expanded = null
    }
    // Entry pills keep 48dp touch targets through Compose clickable without inflating layout height, so keep compact
    // token margins around the bar. Measure the entry bar (and optional under-slot) first so an expanded tray card
    // only takes the remaining room and never squeezes the entry bar or pushes the composer below out of view when
    // the IME is up.
    val dimensions = AssistantTrayDimensions(modifier, Tokens.Space.m,
        Tokens.Space.xs, Tokens.Space.xxs, Tokens.Space.xxs, Tokens.Space.xs, Tokens.Space.xs, Tokens.MinTouch.android, LocalConfiguration.current.screenHeightDp.dp)
    val expandedDecisions = remember { mutableStateMapOf<String, Boolean>() }
    LaunchedEffect(state.expanded) {
        if (state.expanded != AssistantTray.NeedsYou) expandedDecisions.clear()
        if (state.expanded == null && acceptVerificationsUi.shownExternally) acceptVerificationsUi.clearFeedback()
    }
    val hasExpandedDecision = state.expanded == AssistantTray.NeedsYou && expandedDecisions.isNotEmpty()
    val density = LocalDensity.current
    val imeOpen = WindowInsets.ime.getBottom(density) > 0
    val expandedTargetCap = minOf(
        dimensions.screenHeight * AssistantTrayTokens.expandedMaximumHeightFraction,
        AssistantTrayTokens.expandedMaximumHeight,
    )
    val effectiveCap by animateDpAsState(
        targetValue = if (hasExpandedDecision && !imeOpen) expandedTargetCap else AssistantTrayTokens.maximumHeight,
        animationSpec = if (PersonaTheme.reduceMotion) SharedMotion.instant() else SharedMotion.reveal(),
        label = "assistant-tray-cap",
    )
    AssistantTrayLayout(
        dimensions = dimensions,
        maximumCap = effectiveCap,
        maximumListHeight = { trayChromeHeight ->
            val base = maximumHeightForChrome?.invoke(trayChromeHeight) ?: maximumHeight()
            if (hasExpandedDecision && !imeOpen) maxOf(base, effectiveCap) else base
        },
    ) {
        state.expanded?.let { tray ->
            JCard(
                Modifier.layoutId(AssistantTrayCardSlot).fillMaxWidth().testTag("assistant-tray-${tray.tag}"),
                padding = dimensions.cardPadding,
            ) {
                LazyColumn(contentPadding = PaddingValues(bottom = Tokens.Space.xs)) {
                    item {
                        val count = when (tray) {
                            AssistantTray.NeedsYou -> needsCount
                            AssistantTray.Running -> runningProjection.count
                            AssistantTray.Verify -> entries.verify.size
                            AssistantTray.Parked -> entries.parkedCount
                            AssistantTray.Finished -> entries.finished.size
                            AssistantTray.HeldPushes -> heldGroups.total
                        }
                        TrayPanelHeader(
                            title = stringResource(tray.label),
                            countText = pluralStringResource(R.plurals.chat_tray_items, count, count),
                            badgeText = if (tray == AssistantTray.Running && pipelineActiveCount > 0) {
                                val pulse = pluralStringResource(R.plurals.chat_pipeline_pulse, pipelineActiveCount, pipelineActiveCount)
                                if (pipelineNeedsCount > 0) {
                                    pulse + resources.getString(R.string.chat_pipeline_dock_multi_needs_suffix, pipelineNeedsCount)
                                } else {
                                    pulse
                                }
                            } else null,
                            badgeAlert = tray == AssistantTray.Running && pipelineNeedsCount > 0,
                            onClose = { state.expanded = null },
                            action = trayPanelAction(
                                tray = tray,
                                host = host,
                                approvals = approvals,
                                acceptBatch = displayAcceptBatch.takeIf { tray == AssistantTray.Verify },
                                acceptingVerifications = acceptingVerifications,
                                onAcceptAll = { batch -> acceptVerificationsUi.pendingConfirm = batch },
                                dockCount = boardCount,
                                onApprove = onApprove,
                                enabled = enabled,
                                busy = busy,
                                heldLoading = heldLoading,
                                onDismissSeen = if (seen.isEmpty()) null else ({
                                    clearFinished(seen, resources.getString(R.string.chat_tray_finished_cleared_seen))
                                }),
                            ),
                        )
                    }
                    when (tray) {
                        AssistantTray.NeedsYou -> needsYouTrayItems(
                            host = host,
                            needsCount = needsCount,
                            needsGroups = needsGroups,
                            asking = asking,
                            own = own,
                            plansWaiting = plansWaiting,
                            deciding = deciding,
                            drafts = drafts,
                            todos = todos,
                            bySession = bySession,
                            progressByTodo = progressByTodo,
                            taskBusy = taskBusy,
                            enabled = enabled,
                            busy = busy,
                            expandedDecisions = expandedDecisions,
                            onApprove = onApprove,
                            onReview = onReview,
                            onSend = onSend,
                            onPlan = onPlan,
                        )
                        AssistantTray.Verify -> verifyTrayItems(
                            verify = entries.verify,
                            host = host,
                            progressByTodo = progressByTodo,
                            enabled = enabled,
                            acceptVerificationsUi = acceptVerificationsUi,
                        )
                        // How a task ended, instead of a card in the chat (#8237): what finished in the last 24 hours,
                        // newest first, seen or not; one nobody opened yet is new (#10922). The board lists the older ones.
                        AssistantTray.Parked -> {
                            parkedTrayItems(
                                parked = entries.parked,
                                allTodos = todos,
                                nowMs = maxOf(nowMs, System.currentTimeMillis()),
                                host = host,
                                uiState = parkedTrayState,
                            )
                        }
                        AssistantTray.Finished -> {
                            if (entries.finished.isEmpty()) item {
                                JEmptyState(stringResource(R.string.chat_tray_finished_empty), "", icon = PersonaIcons.success)
                            }
                            items(entries.finished, key = { "finished:${it.key}" }) { entry ->
                                FinishedRow(entry, host, feed, bySession, scope) {
                                    clearFinished(mapOf(entry.todo.id to entry.at),
                                        resources.getString(R.string.chat_tray_finished_removed, entry.todo.title))
                                }
                            }
                        }
                        AssistantTray.HeldPushes -> heldPushesTrayItems(
                            heldGroups = heldGroups,
                            heldFailed = heldFailed,
                            heldLoading = heldLoading,
                            p2Open = p2Open,
                            onToggleP2 = { p2Open = !p2Open },
                            host = host,
                            todos = todos,
                        )
                        AssistantTray.Running -> {
                            runningTrayItems(
                                entries = entries,
                                projection = runningProjection,
                                progressByTodo = progressByTodo,
                                plans = plans,
                                bySession = bySession,
                                runningTrayState = runningTrayState,
                                host = host,
                                state = state,
                                enabled = enabled,
                                taskBusy = taskBusy,
                                nowMs = nowMs,
                                shelvedLine = shelvedLine,
                                backgroundRecords = backgroundRecords,
                                onBackground = onBackground,
                            )
                        }
                    }
                }
            }
        }
        if (state.expanded != AssistantTray.Verify && !acceptVerificationsUi.shownExternally) {
            acceptVerificationsUi.feedback?.let { banner ->
                AcceptVerificationsFeedbackStrip(banner, onDismiss = acceptVerificationsUi::clearFeedback)
            }
        }
        if (pipelineDock.open && state.expanded == null && pipelineItems.isNotEmpty()) {
            Box(Modifier.layoutId(AssistantTrayCardSlot).fillMaxWidth()) {
                MainPipelineDockCard(
                    items = pipelineItems,
                    selectedId = pipelineDock.selectedId,
                    onSelect = { pipelineDock.selectedId = it },
                    onOpenTask = { todo ->
                        pipelineDock.open = false
                        pipelineDock.selectedId = null
                        openTask(host, todo)
                    },
                    onSwapRole = { todo, role ->
                        host.tasks.hotSwapRolePipeline(todo, role) { error ->
                            reportPipelineError(error, host, resources, feedback)
                        }
                    },
                    onRecover = { todo, action ->
                        host.tasks.recoverRolePipeline(
                            todo = todo,
                            action = action,
                            onSuccess = {
                                feedback?.notice(resources.getString(R.string.chat_pipeline_recovery_done), FeedbackStyle.Success)
                            },
                        ) { error ->
                            reportPipelineError(error, host, resources, feedback)
                        }
                    },
                    onCancel = { todo ->
                        host.tasks.cancelRolePipeline(todo) { error ->
                            reportPipelineError(error, host, resources, feedback)
                        }
                    },
                    onResume = { todo ->
                        host.tasks.resumeRolePipeline(todo) { error ->
                            reportPipelineError(error, host, resources, feedback)
                        }
                    },
                    onCollapse = { pipelineDock.open = false },
                )
            }
        }
        AssistantTrayEntries(
            state = state,
            showHeldEntry = showHeldEntry,
            needsCount = needsCount,
            runningCount = runningProjection.count,
            verifyCount = entries.verify.size,
            parkedCount = entries.parkedCount,
            finishedCount = entries.finished.size,
            heldCount = heldGroups.total,
            leading = {
                leading?.invoke()
                if (rolesOn && pipelineItems.isNotEmpty()) {
                    MainPipelineDockCapsule(
                        items = pipelineItems,
                        expanded = pipelineDock.open,
                        handoffFlash = pipelineDock.handoffFlash,
                        onToggle = {
                            if (pipelineDock.open) {
                                pipelineDock.open = false
                            } else {
                                state.expanded = null
                                pipelineDock.open = true
                                if (pipelineItems.size == 1) pipelineDock.selectedId = pipelineItems.first().todo.id
                            }
                        },
                    )
                }
            },
        )
        under?.invoke()
    }
    AcceptVerificationsDialogHost(
        uiState = acceptVerificationsUi,
        host = host,
        busy = acceptingVerifications,
        scope = scope,
    )
}

@Stable
private class AssistantPipelineDockState(
    val items: List<RolePipelineDockItem>,
    val activeCount: Int,
    val needsCount: Int,
    private val openState: MutableState<Boolean>,
    private val selectedIdState: MutableState<String?>,
    private val handoffFlashState: MutableState<String?>,
) {
    var open by openState
    var selectedId by selectedIdState
    val handoffFlash by handoffFlashState
}

@Composable
private fun rememberAssistantPipelineDockState(
    rolesOn: Boolean,
    conversation: String,
    everyTodo: Boolean,
    manager: String?,
    todos: List<Todo>,
    bySession: Map<SessionKey, Session>,
    conversationTaskCards: List<AssistantTaskCard>,
    feed: List<FeedItem>,
    plans: Map<String, TaskPlan>,
    trayExpanded: Boolean,
    resources: Resources,
): AssistantPipelineDockState {
    val openState = remember(conversation) { mutableStateOf(false) }
    val selectedIdState = remember(conversation) { mutableStateOf<String?>(null) }
    val lingerDeadlines = remember(conversation) { mutableStateMapOf<String, Long>() }
    val lingerIds = lingerDeadlines.keys.toSet()
    val seenActive = remember(conversation) { mutableSetOf<String>() }
    val prevStages = remember(conversation) { mutableMapOf<String, Pair<Int, persona.core.contracts.generated.RolePipelineStageKind>>() }
    val handoffFlashState = remember(conversation) { mutableStateOf<String?>(null) }
    val handedOut = remember(rolesOn, conversation, conversationTaskCards, feed, plans) {
        if (!rolesOn) emptySet()
        else MainPipelineDockLogic.conversationHandedOutIds(conversation, conversationTaskCards, feed, plans)
    }
    // Decisions the hub has deferred (`decision_later`, matching Web `activeDecisionLater`): on an older hub a
    // deferred supervisor needs_user round is not the owner's action.
    val deferred = remember(rolesOn, todos) {
        if (!rolesOn) emptySet()
        else MainPipelineDockLogic.deferredDecisionIds(todos)
    }
    val items = remember(rolesOn, todos, bySession, conversation, everyTodo, manager, lingerIds, handedOut, deferred) {
        if (!rolesOn) emptyList()
        else MainPipelineDockLogic.visiblePipelines(
            todos = todos,
            conversation = conversation,
            isMain = everyTodo,
            manager = manager,
            lingerIds = lingerIds,
            deferredDecisions = deferred,
            handedOut = handedOut,
            statusOf = { todo -> todo.triageStatus({ bySession[it] }) },
        )
    }
    val activeCount = remember(rolesOn, todos, conversation, everyTodo, manager, handedOut) {
        if (!rolesOn) 0
        else MainPipelineDockLogic.activeCount(todos, conversation, everyTodo, manager, handedOut)
    }
    val needsCount = remember(items) {
        items.count { MainPipelineDockLogic.needsOwner(it) }
    }
    val scopedTodos = remember(rolesOn, todos, conversation, everyTodo, manager, handedOut) {
        if (!rolesOn) emptyList()
        else todos.filter { MainPipelineDockLogic.belongsToConversation(it, conversation, everyTodo, manager, handedOut) }
    }
    val trackKey = scopedTodos.joinToString("|") {
        val rp = it.rolePipeline
        "${it.id}:${rp?.state?.raw}:${rp?.effectiveState?.raw}:${rp?.attentionState?.raw}:${rp?.current}:${rp?.revision}:${rp?.visibleInDock}:${rp?.humanReason.orEmpty()}"
    }
    LaunchedEffect(rolesOn, conversation, trackKey) {
        if (!rolesOn) return@LaunchedEffect
        val now = System.currentTimeMillis()
        var flashText: String? = null
        for (todo in scopedTodos) {
            val rp = todo.rolePipeline ?: continue
            val state = MainPipelineDockLogic.effectiveState(rp)
            if (MainPipelineDockLogic.isOpenEffectiveState(state) && MainPipelineDockLogic.visibleInDock(todo)) {
                seenActive.add(todo.id)
                val kind = MainPipelineDockLogic.currentStage(rp)?.kind ?: persona.core.contracts.generated.RolePipelineStageKind.Unknown("")
                val prev = prevStages[todo.id]
                if (prev != null && prev.first != rp.current) {
                    val fromWord = resources.getString(MainPipelineDockLogic.stageKindRes(prev.second))
                    val toWord = resources.getString(MainPipelineDockLogic.stageKindRes(kind))
                    flashText = resources.getString(R.string.chat_pipeline_dock_handoff, fromWord, toWord)
                }
                prevStages[todo.id] = rp.current to kind
            } else if (state == persona.core.contracts.generated.RolePipelineEffectiveState.Completed &&
                seenActive.remove(todo.id) &&
                todo.id !in lingerDeadlines
            ) {
                lingerDeadlines[todo.id] = now + 3_000L
            }
        }
        if (flashText != null) {
            handoffFlashState.value = flashText
        }
    }
    LaunchedEffect(handoffFlashState.value) {
        if (handoffFlashState.value == null) return@LaunchedEffect
        delay(1_500)
        handoffFlashState.value = null
    }
    LaunchedEffect(lingerDeadlines.toMap()) {
        if (lingerDeadlines.isEmpty()) return@LaunchedEffect
        val earliest = lingerDeadlines.values.minOrNull() ?: return@LaunchedEffect
        val waitMs = (earliest - System.currentTimeMillis()).coerceAtLeast(0L)
        if (waitMs > 0L) delay(waitMs)
        val now = System.currentTimeMillis()
        val expired = lingerDeadlines.entries.filter { it.value <= now }.map { it.key }
        for (id in expired) lingerDeadlines.remove(id)
    }
    LaunchedEffect(items.isEmpty()) {
        if (items.isEmpty()) {
            openState.value = false
            selectedIdState.value = null
        }
    }
    LaunchedEffect(trayExpanded) {
        if (trayExpanded) openState.value = false
    }
    return AssistantPipelineDockState(items, activeCount, needsCount, openState, selectedIdState, handoffFlashState)
}

private fun androidx.compose.foundation.lazy.LazyListScope.needsYouTrayItems(
    host: AssistantTaskHost,
    needsCount: Int,
    needsGroups: List<NeedsYouGroup>,
    asking: List<NeedsYouEntry>,
    own: List<Interaction>,
    plansWaiting: List<NeedsYouEntry.Plan>,
    deciding: List<NeedsYouEntry.Task>,
    drafts: List<TrayDraft>,
    todos: List<Todo>,
    bySession: Map<SessionKey, Session>,
    progressByTodo: Map<String, TrayProgress>,
    taskBusy: Set<String>,
    enabled: Boolean,
    busy: Boolean,
    expandedDecisions: MutableMap<String, Boolean>,
    onApprove: (List<Pair<Interaction, Resolution>>) -> Unit,
    onReview: (Interaction) -> Unit,
    onSend: (TrayDraft) -> Unit,
    onPlan: (TaskPlan) -> Unit,
) {
    if (needsCount == 0) item { JEmptyState(stringResource(R.string.chat_tray_caught_up), "", icon = PhIcons.CheckCircle) }
    // #4314: one group, as before; with several supervising conversations, each under its title,
    // this conversation's first (its own cards, plans and drafts are in it), the rows unchanged.
    var shownGroupCount = 0
    for (group in needsGroups) {
        val showGroupHeader = needsGroups.size > 1 && (group.entries.isNotEmpty() || (group.conversation == host.conversation && (own.isNotEmpty() || drafts.isNotEmpty())))
        if (showGroupHeader) {
            val firstGroup = shownGroupCount == 0
            shownGroupCount++
            item(key = "needs-group:${group.conversation}") {
                TrayGroupHeader(
                    host.sessions.firstOrNull { it.sessionId == group.conversation }?.displayTitle?.takeIf(String::isNotBlank)
                        ?: stringResource(R.string.chat_tray_other_conversation),
                    first = firstGroup,
                    modifier = Modifier.testTag("assistant-needs-group-${group.conversation}"),
                )
            }
        }
        items(asking.filter(group::has), key = { it.key }) { entry ->
            val (title, asks, tag) = when (entry) {
                is NeedsYouEntry.Task -> Triple(entry.todo.title, entry.asks, "assistant-needs-task-${entry.todo.id}")
                is NeedsYouEntry.Agent -> Triple(entry.asks.first().trayTitle(entry.session) { entry.session.displayTitle }, entry.asks, "assistant-needs-agent-${entry.session.sessionId}")
                else -> return@items
            }
            // one row for the task or Agent: its oldest card, the next one once that is answered
            val request = asks.first()
            val approval = trayApproval(request, bySession[GroupKeys.rawKey(request.sessionKey)])
            Box(Modifier.testTag(tag)) {
                TrayDecisionRow(title, request.headline.shown, if (approval != null) R.string.chat_tray_approve else R.string.chat_tray_review,
                    "assistant-decision-${request.id}", enabled && !busy, onOpen = { onReview(request) }) {
                    if (approval != null) onApprove(listOf(request to approval)) else onReview(request)
                }
            }
        }
        items(own.takeIf { group.conversation == host.conversation }.orEmpty(), key = { "request:${it.id}" }) { request ->
            val approval = trayApproval(request, bySession[GroupKeys.rawKey(request.sessionKey)])
            val asker = bySession[GroupKeys.rawKey(request.sessionKey)]
            TrayDecisionRow(request.trayTitle(asker) { request.sessionTitle ?: asker?.displayTitle },
                request.headline.shown, if (approval != null) R.string.chat_tray_approve else R.string.chat_tray_review,
                "assistant-decision-${request.id}", enabled && !busy, onOpen = { onReview(request) }) {
                if (approval != null) onApprove(listOf(request to approval)) else onReview(request)
            }
        }
        items(plansWaiting.filter(group::has), key = { it.key }) { entry ->
            val plan = entry.plan
            TrayDecisionRow(plan.tasks.joinToString(stringResource(R.string.chat_tasks_list_separator)) { it.title },
                stringResource(R.string.chat_tray_plan_review), R.string.chat_tray_review, "assistant-plan-${plan.id}", enabled && plan.id !in taskBusy,
                onOpen = { onPlan(plan) }) { onPlan(plan) }
        }
        items(deciding.filter(group::has), key = { it.key }) { entry ->
            val todo = entry.todo
            val row = progressByTodo[todo.id]
            val gate = todo.hold?.takeIf { it.unblock == HoldUnblock.User }?.gate
            when {
                todo.ask?.outcome == "decide" || todo.isBlockedDecision -> TaskDecisionCard(
                    todo = todo,
                    host = host,
                    enabled = enabled,
                    onOpen = { openTask(host, todo) },
                    onExpandedChange = { isExpanded ->
                        if (isExpanded) expandedDecisions[todo.id] = true
                        else expandedDecisions.remove(todo.id)
                    },
                )
                todo.reviewState == "user_check" && todo.ask?.askedAt?.isNotBlank() == true ->
                    TaskOwnerDecision(todo, host, enabled = enabled, onOpen = { openTask(host, todo) })
                entry.status == TriageStatus.Failed || entry.status == TriageStatus.Interrupted ->
                    TrayOutcomeRow(entry, host, enabled, taskBusy)
                else -> {
                    val readyToVerify = stringResource(R.string.chat_tray_ready_to_verify)
                    val recheck = todo.supervision?.acceptanceRecheck
                    val parsed = todo.ask?.verdict?.let { trayVerdictText(it, readyToVerify) }
                    val subtitle = recheck?.let { acceptanceRecheckHeadline(it) } ?: parsed?.text ?: gate ?: row?.text.orEmpty()
                    // Unrendered owner acceptance/acknowledgement asks (done/cannot) need the task detail sheet's
                    // TaskOwnerDecision controls; other tasks route through openTask (Agent page first).
                    val openReview: () -> Unit = if (todo.ask?.askedAt?.isNotBlank() == true) {
                        { host.sheet.value = TaskSheet.Task(todo.id) }
                    } else {
                        { openTask(host, todo) }
                    }
                    TrayDecisionRow(
                        todo.title,
                        subtitle,
                        R.string.chat_tray_review,
                        "assistant-review-${row?.id ?: "todo:${todo.id}"}",
                        enabled,
                        verdictTone = parsed?.tone,
                        onOpen = openReview,
                    ) { openReview() }
                }
            }
        }
        val groupDrafts = drafts.takeIf { group.conversation == host.conversation }.orEmpty()
        if (groupDrafts.isNotEmpty()) item {
            TrayGroupHeader(stringResource(R.string.chat_tray_drafts), first = shownGroupCount == 0 && asking.isEmpty() && own.isEmpty() && plansWaiting.isEmpty() && deciding.isEmpty())
        }
        items(groupDrafts, key = { "draft:${if (it is TrayDraft.Feed) it.item.id else it.id}" }) { draft ->
            if (draft is TrayDraft.Feed) {
                Box(Modifier.testTag("assistant-draft-${draft.id}").padding(horizontal = Tokens.Space.s)) {
                    MessageCard(draft.item, host, todos, enabled && !busy)
                }
            } else TrayInboxDraftRow(draft as TrayDraft.Inbox, enabled && !busy && draftPlaceholder(draft.text) == null, "assistant-draft-${draft.id}") { onSend(draft) }
        }
    }
}

private fun androidx.compose.foundation.lazy.LazyListScope.verifyTrayItems(
    verify: List<NeedsYouEntry.Task>,
    host: AssistantTaskHost,
    progressByTodo: Map<String, TrayProgress>,
    enabled: Boolean,
    acceptVerificationsUi: AcceptVerificationsUiState,
) {
    acceptVerificationsUi.feedback?.let { banner ->
        item(key = "verify:accept-all-feedback") {
            AcceptVerificationsFeedbackStrip(banner, onDismiss = acceptVerificationsUi::clearFeedback)
        }
    }
    if (verify.isEmpty()) {
        item(key = "verify:empty") {
            JEmptyState(stringResource(R.string.chat_tray_verify_empty), "", icon = PersonaIcons.success)
        }
    }
    items(verify, key = { "verify:${it.key}" }) { entry ->
        val todo = entry.todo
        if (todo.ask?.askedAt?.isNotBlank() == true) {
            TaskOwnerDecision(todo, host, enabled = enabled, onOpen = { openTask(host, todo) })
        } else {
            val row = progressByTodo[todo.id]
            val readyToVerify = stringResource(R.string.chat_tray_ready_to_verify)
            val recheck = todo.supervision?.acceptanceRecheck
            val parsed = todo.ask?.verdict?.let { trayVerdictText(it, readyToVerify) }
            val subtitle = recheck?.let { acceptanceRecheckHeadline(it) }
                ?: parsed?.text
                ?: row?.text?.takeIf(String::isNotBlank)
                ?: readyToVerify
            TrayDecisionRow(
                todo.title,
                subtitle,
                R.string.chat_tray_review,
                "assistant-review-${row?.id ?: "todo:${todo.id}"}",
                enabled,
                verdictTone = parsed?.tone,
                onOpen = { openTask(host, todo) },
            ) { openTask(host, todo) }
        }
    }
}

private fun androidx.compose.foundation.lazy.LazyListScope.heldPushesTrayItems(
    heldGroups: persona.core.domain.tasks.HeldPushGroups,
    heldFailed: Boolean,
    heldLoading: Boolean,
    p2Open: Boolean,
    onToggleP2: () -> Unit,
    host: AssistantTaskHost,
    todos: List<Todo>,
) {
    if (heldFailed) item {
        JRow(stringResource(R.string.chat_tray_held_load_failed), modifier = Modifier.testTag("assistant-held-error"))
    }
    if (heldGroups.total == 0 && !heldLoading) item {
        JEmptyState(stringResource(R.string.chat_tray_held_empty), "", icon = PhIcons.BellSimple)
    }
    if (heldGroups.p1.isNotEmpty()) {
        item { JSectionHeader(stringResource(R.string.chat_tray_held_p1, heldGroups.p1.size)) }
        items(heldGroups.p1, key = { it.id }) { item ->
            HeldPushRow(item, host, todos)
        }
    }
    if (heldGroups.p2.isNotEmpty()) {
        item(key = "held:p2-header") {
            JCollapsibleSectionHeader(
                title = stringResource(R.string.chat_tray_held_p2, heldGroups.p2.size),
                open = p2Open,
                onToggle = onToggleP2,
                modifier = Modifier.testTag("assistant-held-p2-header"),
                toggleTestTag = "assistant-held-p2-toggle",
                iconTestTag = "assistant-held-p2-icon",
            )
        }
        if (p2Open) items(heldGroups.p2, key = { it.id }) { item ->
            HeldPushRow(item, host, todos)
        }
    }
}

private fun androidx.compose.foundation.lazy.LazyListScope.runningTrayItems(
    entries: persona.core.domain.tasks.AssistantEntries,
    projection: RunningTrayProjection,
    progressByTodo: Map<String, TrayProgress>,
    plans: Map<String, TaskPlan>,
    bySession: Map<SessionKey, Session>,
    runningTrayState: RunningTrayUiState,
    host: AssistantTaskHost,
    state: AssistantTrayState,
    enabled: Boolean,
    taskBusy: Set<String>,
    nowMs: Long,
    shelvedLine: Boolean,
    backgroundRecords: Boolean,
    onBackground: (() -> Unit)?,
) {
    val rowStepsByTodo = projection.rowSteps
    val visibleActive = projection.active
    val visibleQueued = projection.queued
    val visibleNotStarted = projection.notStarted
    items(visibleActive, key = { it.key }) { entry ->
        when (entry) {
            is RunningEntry.Task -> {
                if (entry.status == TriageStatus.UsageLimit) {
                    TrayUsageLimitRow(entry, host, enabled, taskBusy, nowMs)
                } else {
                    val projected = progressByTodo[entry.todo.id] ?: TrayProgress("todo:${entry.todo.id}", entry.todo.title, todo = entry.todo)
                    // Only replace the projection's state when a shared Agent's requests belong elsewhere (#7531)
                    // or when pending cards are held by the supervisor (#17453).
                    val row = when {
                        entry.hasAgentsElsewhere -> projected.copy(blocked = false,
                            stopped = entry.status == TriageStatus.Unread || entry.status == TriageStatus.FollowUp)
                        entry.supervisorHandling -> projected.copy(blocked = false, stopped = false)
                        else -> projected
                    }
                    val rowSteps = rowStepsByTodo[entry.todo.id]
                    val hasWorkingSubtask = rowSteps?.steps?.any { it.state == RowStepState.Working } == true
                    val hasActiveSubtask = hasWorkingSubtask ||
                        rowSteps?.steps?.any { it.state == RowStepState.NeedsYou || it.state == RowStepState.Open } == true
                    val leadSession = host.tasks.leadOfAgents(host.tasks.agentsOf(entry.todo, bySession), host.pending)
                    val plannedTask = planTaskOf(entry.todo, plans)
                    TrayProgressRow(
                        row = row,
                        host = host,
                        leadSession = leadSession,
                        plannedTask = plannedTask,
                        activity = entry.activity,
                        agentWaiting = entry.waiting,
                        working = entry.status == TriageStatus.Working || hasWorkingSubtask,
                        supervisorReview = entry.supervisorReview,
                        supervisorHandling = entry.supervisorHandling,
                        undispatched = entry.todo.isUndispatchedRunningTodo(entry.status) && !hasActiveSubtask,
                        showPipelineRail = host.collaborationRolesEnabled,
                        pipelineStopped = entry.todo.rolePipeline?.let { MainPipelineDockLogic.stoppedState(it, entry.status) },
                        rowSteps = rowSteps,
                        expanded = entry.todo.id in runningTrayState.expandedIds,
                        onToggleExpand = { runningTrayState.toggleRow(entry.todo.id) },
                        onOpenTask = { openTask(host, it) },
                        onOpenAgent = { host.onOpen(it) },
                        onClick = { openTask(host, entry.todo) },
                    )
                }
            }
            is RunningEntry.Agent -> {
                TrayStandaloneAgentRow(entry = entry, host = host)
            }
        }
    }
    if (visibleQueued.isNotEmpty()) {
        item(key = "running:queued-header") {
            TrayGroupHeader(
                title = stringResource(R.string.chat_tray_overview_queued_group, visibleQueued.size),
                first = visibleActive.isEmpty(),
                modifier = Modifier.testTag("assistant-details-queued-header"),
            )
        }
        items(visibleQueued, key = { it.entry.key }) { queuedTask ->
            val entry = queuedTask.entry
            val projected = progressByTodo[entry.todo.id]
                ?: TrayProgress("todo:${entry.todo.id}", entry.todo.title, todo = entry.todo)
            val queuedSteps = rowStepsByTodo[entry.todo.id]?.takeIf { it.steps.isNotEmpty() }
            val leadSession = host.tasks.leadOfAgents(host.tasks.agentsOf(entry.todo, bySession), host.pending)
            val plannedTask = planTaskOf(entry.todo, plans)
            TrayProgressRow(
                row = projected,
                host = host,
                leadSession = leadSession,
                plannedTask = plannedTask,
                activity = entry.activity,
                agentWaiting = entry.waiting,
                working = false,
                supervisorReview = false,
                supervisorHandling = false,
                queued = true,
                waitingOnTitles = queuedTask.waitingOnTitles,
                showPipelineRail = host.collaborationRolesEnabled,
                pipelineStopped = entry.todo.rolePipeline?.let { MainPipelineDockLogic.stoppedState(it, entry.status) },
                rowSteps = queuedSteps,
                expanded = entry.todo.id in runningTrayState.expandedIds,
                onToggleExpand = if (queuedSteps != null) ({ runningTrayState.toggleRow(entry.todo.id) }) else null,
                onOpenTask = { openTask(host, it) },
                onOpenAgent = { host.onOpen(it) },
                onClick = { openTask(host, entry.todo) },
            )
        }
    }
    runningNotStartedItems(
        notStarted = visibleNotStarted,
        expanded = runningTrayState.notStartedOpen,
        onToggle = runningTrayState::toggleNotStarted,
        host = host,
        rowStepsByTodo = rowStepsByTodo,
        expandedRowIds = runningTrayState.expandedIds,
        onToggleRow = runningTrayState::toggleRow,
    )
    // Open tasks with no progress for 48 hours: one quiet line under the rows, not counted; the board
    // lists them (iOS `shelvedLine`, Glass).
    if (shelvedLine && entries.shelved.isNotEmpty()) item(key = "shelved") {
        TrayShelvedLine(entries.shelved.size) { state.expanded = null; host.sheet.value = TaskSheet.Board }
    }
    val hasBackgroundEntry = backgroundRecords && onBackground != null
    if (hasBackgroundEntry) item(key = "background-records") {
        JRow(
            stringResource(R.string.chat_tray_background),
            onClick = onBackground,
            modifier = Modifier.testTag("assistant-tray-background"),
            leadingIcon = PhIcons.Clock,
        )
    }
    if (!projection.hasVisibleRows && !hasBackgroundEntry &&
        !(shelvedLine && entries.shelved.isNotEmpty())) item(key = "running:empty") {
        JEmptyState(stringResource(R.string.chat_tray_no_progress), "", icon = PhIcons.ListChecks)
    }
}

@Composable
private fun trayPanelAction(
    tray: AssistantTray,
    host: AssistantTaskHost,
    approvals: List<Pair<Interaction, Resolution>>,
    acceptBatch: AcceptVerificationsBatch?,
    acceptingVerifications: Boolean,
    onAcceptAll: (AcceptVerificationsBatch) -> Unit,
    dockCount: Int,
    onApprove: (List<Pair<Interaction, Resolution>>) -> Unit,
    enabled: Boolean,
    busy: Boolean,
    heldLoading: Boolean,
    onDismissSeen: (() -> Unit)?,
): (@Composable RowScope.() -> Unit)? = when {
    tray == AssistantTray.NeedsYou && approvals.isNotEmpty() -> ({
        if (approvals.isNotEmpty()) {
            JButton(
                stringResource(R.string.chat_tray_approve_all),
                { onApprove(approvals) },
                modifier = Modifier.testTag("assistant-approve-all"),
                kind = JButtonKind.Quiet,
                size = JButtonSize.Small,
                enabled = enabled && !busy,
            )
        }
    })
    tray == AssistantTray.Verify || tray == AssistantTray.Running || tray == AssistantTray.Parked || tray == AssistantTray.Finished -> ({
        if (acceptBatch != null) {
            AcceptAllVerificationsButton(
                count = acceptBatch.count,
                enabled = enabled && !busy && !acceptingVerifications,
                loading = acceptingVerifications,
                onClick = { onAcceptAll(acceptBatch) },
            )
        }
        if (tray == AssistantTray.Finished) onDismissSeen?.let { onDismiss ->
            JButton(
                text = stringResource(R.string.chat_tray_finished_clear_seen),
                onClick = onDismiss,
                kind = JButtonKind.Quiet,
                size = JButtonSize.Small,
            )
        }
        JButton(
            stringResource(R.string.chat_tasks_dock_all, dockCount),
            { host.sheet.value = TaskSheet.Board },
            modifier = Modifier.testTag("assistant-task-board"),
            kind = JButtonKind.Quiet,
            size = JButtonSize.Small,
        )
    })
    tray == AssistantTray.HeldPushes -> ({
        JButton(
            stringResource(R.string.chat_tasks_retry),
            { host.tasks.refreshPushIntercepts() },
            modifier = Modifier.testTag("assistant-held-retry"),
            kind = JButtonKind.Quiet,
            size = JButtonSize.Small,
            enabled = !heldLoading,
        )
    })
    else -> null
}

@Composable
private fun AssistantTrayEntries(
    state: AssistantTrayState,
    showHeldEntry: Boolean,
    needsCount: Int,
    runningCount: Int,
    verifyCount: Int,
    parkedCount: Int,
    finishedCount: Int,
    heldCount: Int,
    leading: (@Composable () -> Unit)?,
) {
    // Content-width entries at the leading edge; overflowing trays or large fonts scroll with soft edge fades.
    AssistantTrayBar(Modifier.testTag("assistant-tray-bar")) {
        leading?.invoke()
        // Verify, Parked and Finished are there while they have rows or their tray is open (an emptied tray stays reachable till it closes)
        for (tray in AssistantTray.entries.filter {
            (it != AssistantTray.HeldPushes || showHeldEntry) &&
                (it != AssistantTray.Verify || verifyCount > 0 || state.expanded == AssistantTray.Verify) &&
                (it != AssistantTray.Parked || parkedCount > 0 || state.expanded == AssistantTray.Parked) &&
                (it != AssistantTray.Finished || finishedCount > 0 || state.expanded == AssistantTray.Finished)
        }) key(tray) {
            // the open entry shows whole, its count and caret included, however far the row scrolls for it (the web's
            // scrollIntoView): with three entries a phone's row can end in the middle of the last one
            val reveal = remember { BringIntoViewRequester() }
            val open = state.expanded == tray
            LaunchedEffect(open) { if (open) reveal.bringIntoView() }
            val count = when (tray) {
                AssistantTray.NeedsYou -> needsCount
                AssistantTray.Running -> runningCount
                AssistantTray.Verify -> verifyCount
                AssistantTray.Parked -> parkedCount
                AssistantTray.Finished -> finishedCount
                AssistantTray.HeldPushes -> heldCount
            }
            val hint = stringResource(when (tray) {
                AssistantTray.NeedsYou -> if (count > 0) R.string.chat_tray_hint_needs else R.string.chat_tray_hint_needs_empty
                AssistantTray.Running -> if (count > 0) R.string.chat_tray_hint_running else R.string.chat_tray_hint_running_empty
                AssistantTray.Verify -> R.string.chat_tray_hint_verify
                AssistantTray.Parked -> R.string.chat_tray_hint_parked
                AssistantTray.Finished -> R.string.chat_tray_hint_finished
                AssistantTray.HeldPushes -> R.string.chat_tray_hint_held
            })
            AssistantTrayEntry(stringResource(tray.label), count, when (tray) {
                AssistantTray.NeedsYou -> AssistantTrayTone.Pending
                AssistantTray.Running -> AssistantTrayTone.Progress
                AssistantTray.Verify -> AssistantTrayTone.Verify
                AssistantTray.Parked -> AssistantTrayTone.Parked
                AssistantTray.Finished -> AssistantTrayTone.Finished
                AssistantTray.HeldPushes -> AssistantTrayTone.Pending
            }, open,
                stringResource(if (open) R.string.chat_tray_expanded else R.string.chat_tray_collapsed),
                { state.toggle(tray) }, Modifier.testTag("assistant-entry-${tray.tag}").bringIntoViewRequester(reveal),
                enabled = true, hint = hint)
        }
    }
}

/**
 * Inline layout for the optional expanded tray card above the permanent entry bar (and optional [under] slot).
 * Non-card children are measured first so the entry bar stays visible; the expanded card receives at most
 * the remaining height inside [constraints] and [maximumListHeight], collapsing cleanly to zero height
 * when no list room remains instead of drawing an empty padded shell or crowding the composer.
 */
@Composable
private inline fun AssistantTrayLayout(
    dimensions: AssistantTrayDimensions,
    maximumCap: Dp = AssistantTrayTokens.maximumHeight,
    noinline maximumListHeight: (Dp) -> Dp,
    content: @Composable () -> Unit,
) {
    val latestMax by rememberUpdatedState(maximumListHeight)
    val latestCap by rememberUpdatedState(maximumCap)
    val policy = remember(dimensions) {
        assistantTrayMeasurePolicy(
            dimensions.horizontalPadding, dimensions.expandedTopPadding, dimensions.collapsedTopPadding,
            dimensions.bottomPadding, dimensions.verticalGap, dimensions.cardPadding, dimensions.minimumListHeight,
            maximumCap = { latestCap },
            maximumListHeight = { latestMax(it) },
        )
    }
    Layout(content = content, modifier = dimensions.modifier, measurePolicy = policy)
}

private fun assistantTrayMeasurePolicy(
    horizontalPadding: Dp,
    expandedTopPadding: Dp,
    collapsedTopPadding: Dp,
    bottomPadding: Dp,
    verticalGap: Dp,
    cardPadding: Dp,
    minimumListHeight: Dp,
    maximumCap: () -> Dp = { AssistantTrayTokens.maximumHeight },
    maximumListHeight: (Dp) -> Dp,
) = MeasurePolicy { measurables, constraints ->
    val horizontalPadPx = horizontalPadding.roundToPx()
    val expandedTopPadPx = expandedTopPadding.roundToPx()
    val collapsedTopPadPx = collapsedTopPadding.roundToPx()
    val bottomPadPx = bottomPadding.roundToPx()
    val gapPx = verticalGap.roundToPx()
    val cardVertPadPx = cardPadding.roundToPx() * 2
    val minListHeightPx = minimumListHeight.roundToPx()
    val contentMaxWidth = (constraints.maxWidth - horizontalPadPx * 2).coerceAtLeast(0)
    val childLoose = constraints.copy(minWidth = 0, maxWidth = contentMaxWidth, minHeight = 0)

    val placeables = arrayOfNulls<Placeable>(measurables.size)
    var cardIndex = -1
    var nonCardHeight = 0
    var nonCardCount = 0
    for (index in measurables.indices) {
        val measurable = measurables[index]
        if (measurable.layoutId === AssistantTrayCardSlot) {
            cardIndex = index
            continue
        }
        val gapBefore = if (nonCardCount > 0) gapPx else 0
        val maxChildHeight = if (constraints.hasBoundedHeight) {
            (constraints.maxHeight - collapsedTopPadPx - bottomPadPx - nonCardHeight - gapBefore).coerceAtLeast(0)
        } else {
            constraints.maxHeight
        }
        val placeable = measurable.measure(childLoose.copy(maxHeight = maxChildHeight))
        placeables[index] = placeable
        nonCardHeight += gapBefore + placeable.height
        nonCardCount++
    }

    var cardPlaced = false
    if (cardIndex >= 0) {
        val cardGapPx = if (nonCardCount > 0) gapPx else 0
        val trayChromeHeightPx = nonCardHeight + expandedTopPadPx + bottomPadPx + cardGapPx + cardVertPadPx
        val requestedCapPx = minOf(maximumListHeight(trayChromeHeightPx.toDp()), maximumCap())
            .roundToPx().coerceAtLeast(0)
        val constraintListRoomPx = if (constraints.hasBoundedHeight) {
            (constraints.maxHeight - trayChromeHeightPx).coerceAtLeast(0)
        } else {
            requestedCapPx
        }
        val finalListMaxPx = minOf(requestedCapPx, constraintListRoomPx)
        // Only place the expanded tray card when at least one touch-height row fits; otherwise collapse it
        // cleanly to zero height so no empty padded sliver appears and the composer keeps full priority.
        if (finalListMaxPx >= minListHeightPx) {
            val cardPlaceable = measurables[cardIndex].measure(
                childLoose.copy(maxHeight = finalListMaxPx + cardVertPadPx),
            )
            placeables[cardIndex] = cardPlaceable
            cardPlaced = true
        }
    }

    val maxChildWidth = placeables.maxOfOrNull { it?.width ?: 0 } ?: 0
    val totalWidth = constraints.constrainWidth(maxChildWidth + horizontalPadPx * 2)
    var placedCount = 0
    var placedContentHeight = 0
    for (placeable in placeables) {
        if (placeable != null) {
            if (placedCount > 0) placedContentHeight += gapPx
            placedContentHeight += placeable.height
            placedCount++
        }
    }
    val topPadPx = if (cardPlaced) expandedTopPadPx else if (placedCount > 0) collapsedTopPadPx else 0
    val appliedBottomPadPx = if (placedCount > 0) bottomPadPx else 0
    val totalHeight = topPadPx + placedContentHeight + appliedBottomPadPx
    layout(totalWidth, constraints.constrainHeight(totalHeight)) {
        var y = topPadPx
        var indexPlaced = 0
        for (placeable in placeables) {
            if (placeable != null) {
                if (indexPlaced > 0) y += gapPx
                placeable.placeRelative(horizontalPadPx, y)
                y += placeable.height
                indexPlaced++
            }
        }
    }
}

/**
 * "Message “x”" above the composer while the next message goes straight to a task (iOS `RouteChip`, web `RouteChip`;
 * docs/assistant/unified-entry.md "Routing"); its × hands the message back to Persona. The route is the store's one per
 * conversation, set by a task's Message or by picking the task after @. Every style: where a message goes is behaviour,
 * and each style draws its own chip.
 */
@Composable
internal fun TaskRouteChip(host: AssistantTaskHost, modifier: Modifier = Modifier) {
    val routes by host.tasks.routes.collectAsStateWithLifecycle()
    val todos by host.tasks.todos.collectAsStateWithLifecycle()
    val task = routedTask(routes, todos, host.conversation) ?: return
    // The remove × keeps Android's 48dp touch target, so the chip's row is 48dp high as well.
    Row(modifier.fillMaxWidth().padding(horizontal = Tokens.Space.m, vertical = Tokens.Space.xxs)) {
        JChip(stringResource(R.string.chat_tasks_route_chip, task.title), Modifier.testTag("assistant-route-chip"),
            icon = PhIcons.PaperPlaneTilt, accent = true, onRemove = { host.tasks.setRoute(host.conversation, null) },
            removeLabel = stringResource(R.string.chat_tasks_route_clear))
    }
}

private val AssistantTray.label get() = when (this) {
    AssistantTray.NeedsYou -> R.string.chat_tray_entry_needs_you
    AssistantTray.Running -> R.string.chat_tray_entry_running
    AssistantTray.Verify -> R.string.chat_tray_entry_verify
    AssistantTray.Parked -> R.string.chat_tray_entry_parked
    AssistantTray.Finished -> R.string.chat_tray_entry_finished
    AssistantTray.HeldPushes -> R.string.chat_tray_held_entry
}

/** The test tag part: `assistant-entry-needs` / `assistant-tray-running` / `assistant-tray-verify` / `assistant-tray-parked` / `assistant-tray-finished`. */
internal val AssistantTray.tag get() = when (this) {
    AssistantTray.NeedsYou -> "needs"
    AssistantTray.Running -> "running"
    AssistantTray.Verify -> "verify"
    AssistantTray.Parked -> "parked"
    AssistantTray.Finished -> "finished"
    AssistantTray.HeldPushes -> "held-pushes"
}

@Composable
private fun HeldPushRow(item: HeldPushItem, host: AssistantTaskHost, todos: List<Todo>) {
    val uriHandler = LocalUriHandler.current
    val destination = heldPushDestination(item.record, todos.mapTo(mutableSetOf()) { it.id })
    val action = when (destination) {
        is HeldPushDestination.Todo -> todos.firstOrNull { it.id == destination.id }?.let { todo -> { openTask(host, todo) } }
        is HeldPushDestination.Session -> ({ host.onOpen(SessionKey(destination.machineId, destination.sessionId)) })
        is HeldPushDestination.Url -> ({ uriHandler.openUri(destination.url) })
        null -> null
    }
    val time = remember(item.date) {
        DateTimeFormatter.ofLocalizedTime(FormatStyle.SHORT).withLocale(Locale.getDefault()).withZone(ZoneId.systemDefault()).format(item.date)
    }
    JRow(modifier = Modifier.testTag("assistant-held-${item.id}"), onClick = action, trailing = {
        Row(verticalAlignment = Alignment.CenterVertically) {
            Text(time, style = PersonaTheme.type.micro, color = PersonaTheme.palette.ink3, maxLines = 1)
            if (action != null) JIcon(PersonaIcons.forward, decorative = true, size = Tokens.Space.m, tint = PersonaTheme.palette.ink3)
        }
    }) {
        Column(Modifier.weight(1f)) {
            Text(item.summaries.firstOrNull()?.takeIf(String::isNotBlank) ?: stringResource(R.string.chat_tray_held_untitled),
                style = PersonaTheme.type.body, color = PersonaTheme.palette.ink, maxLines = 3, overflow = TextOverflow.Ellipsis)
            item.summaries.drop(1).forEach { summary ->
                Text(summary, style = PersonaTheme.type.caption, color = PersonaTheme.palette.ink2, maxLines = 2, overflow = TextOverflow.Ellipsis)
            }
            Text(listOfNotNull(
                when (item.record.reason) {
                    "ln_dedup_12h" -> stringResource(R.string.chat_tray_held_reason_dedup)
                    "ln_p2_silent" -> stringResource(R.string.chat_tray_held_reason_p2)
                    else -> stringResource(R.string.chat_tray_held_reason_p1)
                },
                item.record.manager?.takeIf(String::isNotBlank),
            ).joinToString(" · "), style = PersonaTheme.type.caption, color = PersonaTheme.palette.ink3, maxLines = 2, overflow = TextOverflow.Ellipsis)
        }
    }
}

@Composable
private fun RowScope.TrayPanelHeaderTitle(title: String, countText: String) {
    val palette = PersonaTheme.palette
    Text(
        title,
        Modifier.weight(1f, fill = false),
        style = PersonaTheme.type.callout.copy(fontWeight = FontWeight.SemiBold),
        color = palette.ink,
        maxLines = 1,
        overflow = TextOverflow.Ellipsis,
    )
    Text("·", style = PersonaTheme.type.caption, color = palette.ink3, maxLines = 1)
    Text(
        countText,
        style = PersonaTheme.type.caption,
        color = palette.ink3,
        maxLines = 1,
    )
}

private fun reportPipelineError(
    error: Throwable,
    host: AssistantTaskHost,
    resources: Resources,
    feedback: AppFeedback?,
) {
    val status = hubCodedFailure(error)?.status
    val (resId, refresh) = MainPipelineDockLogic.recoveryFailure(status)
    if (refresh) host.tasks.reloadTodos()
    feedback?.notice(resources.getString(resId), FeedbackStyle.Error)
}

@Composable
private fun TrayPanelHeader(
    title: String,
    countText: String,
    onClose: () -> Unit,
    badgeText: String? = null,
    badgeAlert: Boolean = false,
    action: (@Composable RowScope.() -> Unit)? = null,
) {
    val palette = PersonaTheme.palette
    val horizontalGap = Tokens.Space.xs
    val verticalGap = Tokens.Space.xxs
    val minTitleWidth = Tokens.Size.box80
    val headerModifier = Modifier.fillMaxWidth()
        .padding(start = Tokens.Space.m, end = Tokens.Space.xs, top = Tokens.Space.xs, bottom = Tokens.Space.xs)
        .semantics { heading() }
        .testTag("assistant-tray-header")
    Layout(
        content = {
            Row(
                verticalAlignment = Alignment.CenterVertically,
                horizontalArrangement = Arrangement.spacedBy(Tokens.Space.sm),
            ) {
                TrayPanelHeaderTitle(title, countText)
                if (!badgeText.isNullOrBlank()) {
                    Text(
                        text = badgeText,
                        style = PersonaTheme.type.micro,
                        color = if (badgeAlert) palette.cautionText else palette.accent,
                        maxLines = 1,
                        modifier = Modifier
                            .testTag("assistant-tray-pipeline-pulse")
                            .clip(CircleShape)
                            .background(palette.accentSoft)
                            .padding(horizontal = Tokens.Space.xs, vertical = Tokens.Space.xxs),
                    )
                }
            }
            Row(
                verticalAlignment = Alignment.CenterVertically,
                horizontalArrangement = Arrangement.spacedBy(Tokens.Space.xxs),
            ) {
                action?.invoke(this)
                JIconButton(
                    icon = PersonaIcons.close,
                    contentDescription = stringResource(persona.core.designsystem.R.string.designsystem_close),
                    onClick = onClose,
                    modifier = Modifier.testTag("assistant-tray-close"),
                    raised = false,
                    tint = palette.ink3,
                )
            }
        },
        modifier = headerModifier,
    ) { measurables, constraints ->
        val hGap = horizontalGap.roundToPx()
        val vGap = verticalGap.roundToPx()
        val loose = constraints.copy(minWidth = 0, minHeight = 0)
        val actionPlaceable = measurables[1].measure(loose)
        val remainingWidth = constraints.maxWidth - actionPlaceable.width - hGap
        val singleLineFits = remainingWidth >= minTitleWidth.roundToPx()
        val headingPlaceable = measurables[0].measure(
            loose.copy(maxWidth = if (singleLineFits) remainingWidth else constraints.maxWidth),
        )
        if (singleLineFits && headingPlaceable.width + hGap + actionPlaceable.width <= constraints.maxWidth) {
            val height = maxOf(headingPlaceable.height, actionPlaceable.height)
            layout(constraints.maxWidth, height) {
                headingPlaceable.placeRelative(0, (height - headingPlaceable.height) / 2)
                actionPlaceable.placeRelative(
                    (constraints.maxWidth - actionPlaceable.width).coerceAtLeast(0),
                    (height - actionPlaceable.height) / 2,
                )
            }
        } else {
            val height = headingPlaceable.height + vGap + actionPlaceable.height
            layout(constraints.maxWidth, height) {
                headingPlaceable.placeRelative(0, 0)
                actionPlaceable.placeRelative(
                    (constraints.maxWidth - actionPlaceable.width).coerceAtLeast(0),
                    headingPlaceable.height + vGap,
                )
            }
        }
    }
}

@Composable
private fun TrayGroupHeader(title: String, first: Boolean, modifier: Modifier = Modifier) {
    val palette = PersonaTheme.palette
    Column(modifier.fillMaxWidth()) {
        if (!first) JDivider(Modifier.padding(horizontal = Tokens.Space.m, vertical = Tokens.Space.xs))
        Text(
            title,
            modifier = Modifier
                .fillMaxWidth()
                .padding(
                    start = Tokens.Space.m,
                    end = Tokens.Space.m,
                    top = if (first) Tokens.Space.xs else Tokens.Space.xxs,
                    bottom = Tokens.Space.xxs,
                )
                .semantics { heading() },
            style = PersonaTheme.type.labelSmall.copy(fontWeight = FontWeight.Medium),
            color = palette.ink3,
            maxLines = 1,
            overflow = TextOverflow.Ellipsis,
        )
    }
}

/** The full-body tray draft row (U1-V1/V2): the body is readable and expandable here, never a clipped one-line row. */
@Composable
private fun TrayInboxDraftRow(draft: TrayDraft.Inbox, enabled: Boolean, tag: String, onSend: () -> Unit) {
    val palette = PersonaTheme.palette
    val type = PersonaTheme.type
    val shape = PersonaTheme.shapes.controlShape
    var expanded by remember(draft.id, draft.text) { mutableStateOf(false) }
    var overflows by remember(draft.text) { mutableStateOf(false) }
    val toggleExpanded: () -> Unit = { expanded = !expanded }
    val canExpand = draft.text.lines().size > 2 || draft.text.length > 120
    Column(
        Modifier.fillMaxWidth()
            .clip(shape)
            .stableAlpha(if (enabled) 1f else 0.45f)
            .padding(horizontal = Tokens.Space.m, vertical = Tokens.Space.s)
            .testTag("assistant-draft-row-${draft.id}"),
        verticalArrangement = Arrangement.spacedBy(Tokens.Space.xxs),
    ) {
        Row(verticalAlignment = Alignment.CenterVertically, horizontalArrangement = Arrangement.spacedBy(Tokens.Space.s)) {
            Box(Modifier.size(Tokens.Size.iconXS), contentAlignment = Alignment.Center) {
                AssistantTrayMark(AssistantTrayTone.Pending)
            }
            Column(Modifier.weight(1f), verticalArrangement = Arrangement.spacedBy(Tokens.Space.xxs)) {
                Text(
                    draft.title,
                    style = type.callout.copy(fontWeight = FontWeight.Medium),
                    color = palette.ink,
                    maxLines = 1,
                    overflow = TextOverflow.Ellipsis,
                )
                Text(
                    draft.text,
                    style = type.caption,
                    color = palette.ink2,
                    maxLines = if (expanded) Int.MAX_VALUE else 2,
                    overflow = TextOverflow.Ellipsis,
                    onTextLayout = { layout -> if (!expanded && layout.hasVisualOverflow) overflows = true },
                    modifier = Modifier.testTag("assistant-draft-preview-${draft.id}"),
                )
                if (canExpand || overflows || expanded) {
                    JTextButton(
                        text = stringResource(if (expanded) R.string.chat_tray_row_show_less else R.string.chat_tray_row_show_full),
                        onClick = toggleExpanded,
                        modifier = Modifier.testTag("assistant-draft-expand-${draft.id}"),
                    )
                }
            }
            JButton(
                text = stringResource(R.string.chat_tray_send),
                onClick = onSend,
                modifier = Modifier.testTag(tag),
                kind = JButtonKind.Secondary,
                size = JButtonSize.Small,
                enabled = enabled,
            )
        }
    }
}

@Composable
private fun TrayDecisionRow(
    title: String,
    subtitle: String,
    action: Int,
    tag: String,
    enabled: Boolean,
    verdictTone: VerdictTone? = null,
    onOpen: (() -> Unit)? = null,
    onClick: () -> Unit,
) {
    val palette = PersonaTheme.palette
    val shape = PersonaTheme.shapes.controlShape
    Row(
        Modifier.fillMaxWidth()
            .heightIn(min = Tokens.MinTouch.android)
            .clip(shape)
            .then(if (onOpen != null && enabled) Modifier.clickable(role = Role.Button, onClick = onOpen) else Modifier)
            .stableAlpha(if (enabled) 1f else 0.45f)
            .padding(horizontal = Tokens.Space.m, vertical = Tokens.Space.s),
        verticalAlignment = Alignment.CenterVertically,
        horizontalArrangement = Arrangement.spacedBy(Tokens.Space.s),
    ) {
        Box(Modifier.size(Tokens.Size.iconXS), contentAlignment = Alignment.Center) {
            when (verdictTone) {
                VerdictTone.Done -> JIcon(PersonaIcons.success, decorative = true, size = Tokens.Size.markS, tint = palette.positive)
                VerdictTone.Cannot -> JIcon(PersonaIcons.error, decorative = true, size = Tokens.Size.markS, tint = palette.danger.dot)
                VerdictTone.Decide -> JIcon(PersonaIcons.help, decorative = true, size = Tokens.Size.markS, tint = palette.needsYou.dot)
                else -> AssistantTrayMark(AssistantTrayTone.Pending)
            }
        }
        Column(Modifier.weight(1f), verticalArrangement = Arrangement.spacedBy(Tokens.Space.xxs)) {
            Text(
                title,
                style = PersonaTheme.type.callout.copy(fontWeight = FontWeight.Medium),
                color = palette.ink,
                maxLines = 1,
                overflow = TextOverflow.Ellipsis,
            )
            if (subtitle.isNotBlank()) {
                Text(
                    subtitle,
                    style = PersonaTheme.type.caption,
                    color = palette.ink2,
                    maxLines = 1,
                    overflow = TextOverflow.Ellipsis,
                )
            }
        }
        JButton(
            stringResource(action),
            onClick,
            Modifier.testTag(tag),
            kind = JButtonKind.Secondary,
            size = JButtonSize.Small,
            enabled = enabled,
        )
    }
}

@Composable
internal fun trayBackgroundLine(work: BackgroundWork?): String? {
    work ?: return null
    val parts = mutableListOf<String>()
    if (work.workflows > 0) {
        parts += listOfNotNull(stringResource(R.string.chat_tray_background_workflow), work.workflow?.phase,
            work.workflow?.let { persona.core.domain.sort.WorkflowTimeline.counts(it) },
            (work.workflows - 1).takeIf { it > 0 }?.let { stringResource(R.string.chat_tray_workflow_more, it) }).joinToString(" · ")
    }
    if (work.tasks > 0) parts += stringResource(R.string.chat_tray_background_tasks_running, work.tasks)
    if (work.subagents > 0) parts += stringResource(R.string.chat_tray_subagents_running, work.subagents)
    return parts.joinToString(" · ").ifEmpty { stringResource(R.string.chat_tray_background_running) }
}

@Composable
private fun TrayBackgroundSubtitle(work: BackgroundWork?, fallback: String?) {
    val workflow = work?.workflow
    val palette = PersonaTheme.palette
    if (work != null && workflow != null && work.workflows > 0) {
        Row(Modifier.fillMaxWidth(), horizontalArrangement = Arrangement.spacedBy(Tokens.Space.xs)) {
            Text(workflow.phase ?: stringResource(R.string.chat_tray_background_workflow), Modifier.weight(1f),
                style = PersonaTheme.type.caption, color = palette.ink3, maxLines = 1, overflow = TextOverflow.Ellipsis)
            Text(" · " + persona.core.domain.sort.WorkflowTimeline.counts(workflow) +
                if (work.workflows > 1) " · " + stringResource(R.string.chat_tray_workflow_more, work.workflows - 1) else "",
                style = PersonaTheme.type.caption, color = palette.ink3, maxLines = 1)
        }
        if (work.tasks > 0 || work.subagents > 0) {
            Text(trayBackgroundLine(work.copy(workflows = 0, workflow = null)).orEmpty(), style = PersonaTheme.type.caption,
                color = palette.ink3, maxLines = 1, overflow = TextOverflow.Ellipsis)
        }
    } else fallback?.let { Text(it, style = PersonaTheme.type.caption, color = palette.ink3, maxLines = 1, overflow = TextOverflow.Ellipsis) }
}

/**
 * The clock of a row that waits to be brought back (iOS draws it in `StatusPalette.backgroundWaiting`): Glass in that
 * state's lighter tone ([trayWaitTint]); Brief and Board keep the row's content color.
 */
@Composable
private fun TrayWaitClock() {
    JIcon(PersonaIcons.backgroundWaiting, null, decorative = true, modifier = Modifier.testTag("assistant-wait-clock"),
        tint = trayWaitTint(PersonaTheme.style == AppStyle.Glass, PersonaTheme.palette, LocalContentColor.current))
}

/** The tone of [TrayWaitClock]: the palette's background-waiting dot on Glass, else the [content] color. */
internal fun trayWaitTint(glass: Boolean, palette: PersonaPalette, content: Color): Color =
    if (glass) palette.backgroundWaiting.dot else content

/** "Shelved" and how many, quiet, under In progress's rows (iOS `shelvedLine`): a tap opens the board, which lists them. */
@Composable
private fun TrayShelvedLine(count: Int, onClick: () -> Unit) {
    val palette = PersonaTheme.palette
    JRow(onClick = onClick, modifier = Modifier.testTag("assistant-tray-shelved"), chevron = false, trailing = {
        Text("$count", style = PersonaTheme.type.caption, color = palette.ink3, maxLines = 1)
    }) {
        JIcon(persona.core.designsystem.icons.PersonaIcons.disclosure, null, decorative = true, tint = palette.ink3)
        Spacer(Modifier.width(Tokens.Space.s))
        Text(stringResource(R.string.chat_tray_shelved), style = PersonaTheme.type.body, color = palette.ink2, maxLines = 1,
            overflow = TextOverflow.Ellipsis)
    }
}

internal fun trayPullRequestNumber(reference: String): String? =
    Regex("/(?:pull|merge_requests)/(\\d+)(?:$|[/?#])").find(reference)?.groupValues?.get(1)

@Composable
private fun TrayStandaloneAgentRow(
    entry: RunningEntry.Agent,
    host: AssistantTaskHost,
) {
    val palette = PersonaTheme.palette
    val agent = entry.session
    val identity = rememberStandaloneAgentIdentity(agent, host)
    val now by rememberNow(60_000, identity.lastActiveAt != null)
    val timeText = identity.lastActiveAt?.let { formatLastActive(it, now) }
        ?: stringResource(R.string.chat_handoff_not_active)
    val detail = trayBackgroundLine(entry.activity)
        ?: agent.activity?.takeIf(String::isNotBlank)
        ?: agent.lastText?.takeIf(String::isNotBlank)
    val avatarSpec = identity.avatarSpec
    JRow(
        onClick = { host.onOpen(agent.key) },
        modifier = Modifier.testTag("assistant-agent-${agent.sessionId}"),
        chevron = false,
        trailing = {
            Row(
                verticalAlignment = Alignment.CenterVertically,
                horizontalArrangement = Arrangement.spacedBy(Tokens.Space.xs),
            ) {
                Text(
                    stringResource(if (entry.waiting) R.string.chat_tray_waiting else R.string.chat_tray_working),
                    style = PersonaTheme.type.micro,
                    color = palette.ink3,
                    maxLines = 1,
                )
                JIcon(
                    PersonaIcons.forward,
                    contentDescription = null,
                    size = Tokens.Size.markS,
                    tint = palette.ink3,
                    decorative = true,
                )
            }
        },
    ) {
        if (avatarSpec != null) {
            JAgentAvatar(
                spec = avatarSpec,
                status = if (entry.waiting) Status.Waiting else Status.Working,
                modifier = Modifier.testTag("assistant-agent-avatar-${agent.sessionId}"),
                waiting = entry.waiting,
                spinning = !entry.waiting,
                statusBadgeTag = if (entry.waiting) "assistant-wait-clock" else "assistant-work-spinner",
            )
            Spacer(Modifier.width(Tokens.Space.m))
        } else {
            // iOS: a clock for an agent whose background work only waits, the working mark otherwise
            if (entry.waiting) TrayWaitClock() else JSpinner(Modifier.testTag("assistant-work-spinner"))
            Spacer(Modifier.width(Tokens.Space.s))
        }
        Column(Modifier.weight(1f), verticalArrangement = Arrangement.spacedBy(Tokens.Space.xxs)) {
            Text(
                agent.displayTitle,
                style = PersonaTheme.type.bodyStrong,
                color = palette.ink,
                maxLines = 1,
                overflow = TextOverflow.Ellipsis,
            )
            ProgressAgentMetaLine(
                bindingText = identity.bindingText,
                machineName = identity.machineName,
                machineOffline = identity.machineOffline,
                timeText = timeText,
                modifier = Modifier.testTag("assistant-agent-meta-${agent.sessionId}"),
            )
            TrayBackgroundSubtitle(entry.activity, detail)
        }
    }
}

@Composable
private fun TrayProgressRow(
    row: TrayProgress,
    host: AssistantTaskHost,
    leadSession: Session? = null,
    plannedTask: PlanTask? = null,
    activity: BackgroundWork? = null,
    agentWaiting: Boolean = false,
    working: Boolean = false,
    supervisorReview: Boolean = false,
    supervisorHandling: Boolean = false,
    queued: Boolean = false,
    waitingOnTitles: List<String> = emptyList(),
    undispatched: Boolean = false,
    showPipelineRail: Boolean = false,
    pipelineStopped: RolePipelineStop? = null,
    rowSteps: RowSteps? = null,
    expanded: Boolean = false,
    onToggleExpand: (() -> Unit)? = null,
    onOpenTask: (Todo) -> Unit = {},
    onOpenAgent: (SessionKey) -> Unit = {},
    onClick: () -> Unit,
) {
    val waiting = agentWaiting || (!queued && row.placementWait != null)
    val notStarted = undispatched && !waiting && !queued && !row.blocked && row.plan == null
    val live = !row.done && !row.cancelled
    val work = activity.takeIf { live }
    val opens = live && rowSteps != null && rowSteps.hasExpandableContent && onToggleExpand != null
    val count = if (live) rowSteps?.count else null
    val identity = rememberProgressTaskAgentIdentity(row.todo, leadSession, plannedTask, host)
    val showAvatar = live && !supervisorReview && !row.stopped && identity.avatarSpec != null
    val showAgentMeta = live && (
        !identity.bindingText.isNullOrBlank() ||
            !identity.machineName.isNullOrBlank() ||
            identity.hasAgent
        )
    val now by rememberNow(60_000, showAgentMeta && identity.lastActiveAt != null)
    val timeText = if (identity.hasAgent) {
        identity.lastActiveAt?.let { formatLastActive(it, now) } ?: stringResource(R.string.chat_handoff_not_active)
    } else {
        null
    }
    val avatarWorking = live && (work != null || (working && !waiting))
    val avatarWaiting = live && !avatarWorking && (waiting || queued)
    val avatarStatus = when {
        row.blocked -> Status.NeedsYou
        avatarWorking -> Status.Working
        avatarWaiting -> Status.Waiting
        leadSession != null -> leadSession.status()
        else -> Status.Idle
    }
    val avatarBadgeTag = when {
        avatarWorking -> "assistant-work-spinner"
        avatarWaiting -> "assistant-wait-clock"
        else -> null
    }
    val countLabel = when {
        !live -> null
        count != null -> formatRowStepCount(count)
        row.completed != null && row.total != null && row.total > 0 ->
            stringResource(R.string.chat_tray_progress_steps, row.completed, row.total)
        else -> null
    }
    val activeSubtaskLine = if (live && !queued && row.text.isNullOrBlank()) {
        rowSteps?.activeSubtaskTitle?.let { stringResource(R.string.chat_tray_active_step, it) }
    } else {
        null
    }
    val queuedAfterText = if (queued && waitingOnTitles.isNotEmpty()) {
        stringResource(
            R.string.chat_tray_overview_after,
            waitingOnTitles.take(2).joinToString(stringResource(R.string.chat_tasks_list_separator)),
        )
    } else {
        null
    }
    val baseLine = queuedAfterText
        ?: (if (queued) row.placementWait else null)
        ?: row.whyNotDone?.let { if (it.isEmpty()) stringResource(R.string.chat_tray_stopped) else stringResource(R.string.chat_tray_stopped_reason, it) }
        ?: activeSubtaskLine
        ?: row.text
    val workDetail = trayBackgroundLine(work)
    val subtitleLine = when {
        work != null -> listOfNotNull(countLabel, workDetail).joinToString(" · ").takeIf(String::isNotBlank)
        waiting -> listOfNotNull(countLabel, row.placementWait ?: baseLine).joinToString(" · ").takeIf(String::isNotBlank)
        else -> listOfNotNull(countLabel, baseLine).joinToString(" · ").takeIf(String::isNotBlank)
    }
    val palette = PersonaTheme.palette
    val expandLabel = stringResource(
        if (expanded) persona.core.designsystem.R.string.designsystem_collapse
        else persona.core.designsystem.R.string.designsystem_expand,
    )
    val expandState = stringResource(
        if (expanded) persona.core.designsystem.R.string.designsystem_expanded
        else persona.core.designsystem.R.string.designsystem_collapsed,
    )
    val chevronRotation by animateFloatAsState(
        targetValue = if (expanded) 90f else 0f,
        animationSpec = if (PersonaTheme.reduceMotion) SharedMotion.instant() else SharedMotion.reveal(),
        label = "tray-progress-chevron",
    )
    Column(Modifier.fillMaxWidth()) {
        JRow(
            onClick = if (opens) onToggleExpand else onClick,
            onClickLabel = if (opens) expandLabel else null,
            modifier = Modifier
                .testTag("assistant-progress-${row.id}")
                .then(if (opens) Modifier.semantics { stateDescription = expandState } else Modifier),
            chevron = false,
            trailing = {
                if (row.done) {
                    JIcon(
                        PersonaIcons.done,
                        stringResource(if (row.todo?.supervision?.state == "accepted") R.string.chat_tray_accepted else R.string.chat_tray_done),
                        tint = palette.positive,
                    )
                } else {
                    Row(
                        verticalAlignment = Alignment.CenterVertically,
                        horizontalArrangement = Arrangement.spacedBy(Tokens.Space.xs),
                    ) {
                        // judged finished and with its supervisor for review (`RunningEntry.Task.supervisorReview`), or pending cards held by supervisor (#17453)
                        Text(
                            stringResource(
                                if (work != null) R.string.chat_tray_working
                                else if (live && waiting) R.string.chat_tray_waiting
                                else if (live && supervisorHandling) R.string.chat_tray_supervisor_handling
                                else if (live && supervisorReview) R.string.chat_tray_supervisor_review
                                else if (live && queued) R.string.chat_tray_queued
                                else if (row.cancelled) R.string.chat_tray_cancelled
                                else if (row.blocked) R.string.chat_tray_blocked
                                else if (row.plan != null) R.string.chat_tray_planned
                                else if (row.stopped) R.string.chat_tray_stopped_state
                                else if (notStarted) persona.core.designsystem.R.string.designsystem_core_todo_not_started
                                else R.string.chat_tray_in_progress,
                            ),
                            style = PersonaTheme.type.micro,
                            color = if (row.blocked || row.orphaned != null) palette.cautionText else palette.ink3,
                            maxLines = 1,
                        )
                        if (opens) {
                            JIcon(
                                PersonaIcons.disclosure,
                                contentDescription = null,
                                size = Tokens.Size.markS,
                                tint = palette.ink3,
                                modifier = Modifier
                                    .rotate(chevronRotation)
                                    .testTag("assistant-progress-chevron-${row.id}"),
                                decorative = true,
                            )
                        } else {
                            JIcon(
                                PersonaIcons.forward,
                                contentDescription = null,
                                size = Tokens.Size.markS,
                                tint = palette.ink3,
                                decorative = true,
                            )
                        }
                    }
                }
            },
        ) {
            val avatarSpec = identity.avatarSpec
            if (showAvatar && avatarSpec != null) {
                JAgentAvatar(
                    spec = avatarSpec,
                    status = avatarStatus,
                    modifier = Modifier.testTag("assistant-progress-avatar-${row.id}"),
                    waiting = avatarWaiting,
                    spinning = avatarWorking,
                    dimmed = leadSession == null,
                    statusBadgeTag = avatarBadgeTag,
                )
                Spacer(Modifier.width(Tokens.Space.m))
            } else if (avatarWorking) {
                JSpinner(Modifier.testTag("assistant-work-spinner"))
                Spacer(Modifier.width(Tokens.Space.s))
            } else if (avatarWaiting) {
                TrayWaitClock()
                Spacer(Modifier.width(Tokens.Space.s))
            }
            Column(Modifier.weight(1f), verticalArrangement = Arrangement.spacedBy(Tokens.Space.xxs)) {
                Text(row.title, style = PersonaTheme.type.bodyStrong, color = palette.ink, maxLines = 1, overflow = TextOverflow.Ellipsis)
                if (showAgentMeta) {
                    ProgressAgentMetaLine(
                        bindingText = identity.bindingText,
                        machineName = identity.machineName,
                        machineOffline = identity.machineOffline,
                        timeText = timeText,
                        modifier = Modifier.testTag("assistant-progress-meta-${row.id}"),
                    )
                }
                // nobody works on it: said where the row says what it does, in the caution color (never only the color: the words say it)
                val orphaned = row.orphaned?.takeIf { work == null && !waiting && !queued }
                if (orphaned != null) {
                    Text(
                        orphaned.text(),
                        Modifier.testTag("assistant-orphaned-${row.id}"),
                        style = PersonaTheme.type.caption,
                        color = palette.cautionText,
                        maxLines = 1,
                        overflow = TextOverflow.Ellipsis,
                    )
                } else {
                    TrayBackgroundSubtitle(work, subtitleLine)
                }
                val rowPipeline = row.todo?.rolePipeline?.takeIf { showPipelineRail }
                if (rowPipeline != null) {
                    RolePipelineMiniRail(rowPipeline, pipelineStopped)
                }
                row.pr?.let { reference ->
                    val number = trayPullRequestNumber(reference)
                    Text(
                        if (number == null) reference else stringResource(R.string.chat_tray_pr_number, number),
                        style = PersonaTheme.type.micro,
                        color = palette.ink3,
                        maxLines = 1,
                        overflow = TextOverflow.Ellipsis,
                    )
                }
                val done = count?.value ?: row.completed
                val total = count?.total ?: row.total
                if (live) {
                    val counted = done != null && total != null && total > 0
                    val fraction = if (counted) done!!.toFloat() / total!! else if (row.plan != null) 0f else null
                    // A stopped, queued, or undispatched task draws a bar only for a real count (#3576).
                    // The step count is already spoken on the row's secondary line (Q4); keep it on semantics only.
                    if (fraction != null || (!row.stopped && !queued && !notStarted)) {
                        JLinearProgress(
                            fraction,
                            Modifier.semantics {
                                progressBarRangeInfo = if (counted) ProgressBarRangeInfo(done!!.toFloat(), 0f..total!!.toFloat())
                                else if (row.plan != null) ProgressBarRangeInfo(0f, 0f..1f) else ProgressBarRangeInfo.Indeterminate
                                if (countLabel != null) contentDescription = countLabel
                            },
                            tone = if (row.blocked) Tone.Caution else null,
                            color = if (row.blocked) null else assistantTrayColor(AssistantTrayTone.Progress),
                        )
                    }
                }
            }
        }
        if (opens && expanded && row.todo != null) {
            RowStepsBody(
                todo = row.todo,
                steps = rowSteps,
                onOpenTask = onOpenTask,
                onOpenAgent = onOpenAgent,
                leadingAvatarSlot = showAvatar,
            )
        }
    }
}

/** Whether [entry] is one of this group's rows. */
private fun NeedsYouGroup.has(entry: NeedsYouEntry): Boolean = entries.any { it.key == entry.key }

/**
 * A usage limit still in force (#8237): in progress, caution words, and when it resets. Continue sits under the row,
 * its own tap, only while nothing continues the turn. [nowMs] is the tray's minute tick.
 */
@Composable
private fun TrayUsageLimitRow(entry: RunningEntry.Task, host: AssistantTaskHost, enabled: Boolean, taskBusy: Set<String>, nowMs: Long) {
    val palette = PersonaTheme.palette
    val todo = entry.todo
    val lead = host.tasks.agentsOf(todo, host.sessions).firstOrNull { it.isUsageLimited(nowMs) }
    val subtitle = lead?.let { usageLimitRowSubtitle(it, nowMs) }?.takeIf { it.isNotBlank() }
    val retrying = TasksStore.retryKey(todo.id) in taskBusy
    Column(Modifier.fillMaxWidth().testTag("assistant-tray-usage-limit")) {
        JRow(todo.title, subtitle = subtitle, onClick = { openTask(host, todo) }, trailing = {
            Text(stringResource(R.string.chat_usage_limit), style = PersonaTheme.type.micro, color = palette.cautionText, maxLines = 1)
        })
        if (lead != null && !lead.usageLimitContinues()) {
            Row(Modifier.padding(start = Tokens.Space.m, end = Tokens.Space.s, bottom = Tokens.Space.xs)) {
                JButton(stringResource(R.string.chat_tasks_continue), { host.tasks.retryTask(todo, host.onError) },
                    size = JButtonSize.Small, enabled = enabled, loading = retrying, modifier = Modifier.testTag("assistant-tray-continue"))
            }
        }
    }
}

/**
 * A failed start or a cut-off turn (#8237): a danger wash, ink words, and its own buttons under the row. The row opens
 * the task. Retry and Remove, or Continue, are separate taps.
 */
@OptIn(ExperimentalLayoutApi::class)
@Composable
private fun TrayOutcomeRow(entry: NeedsYouEntry.Task, host: AssistantTaskHost, enabled: Boolean, taskBusy: Set<String>) {
    val palette = PersonaTheme.palette
    val todo = entry.todo
    val failed = entry.status == TriageStatus.Failed
    val lead = host.tasks.lead(todo, host.sessions)
    val cut = Interruption.of(lead)
    val plans by host.tasks.plans.collectAsStateWithLifecycle()
    val features by (host.tasks.features ?: remember { MutableStateFlow(emptySet<String>()) }).collectAsStateWithLifecycle()
    val failedTask = if (failed) planTaskOf(todo, plans) else null
    val instead = retryLauncher(failedTask, features)
    val why = if (failed) startFailureCodeLine(failedTask?.errorCode, failedTask?.errorArgs)
        ?: startFailureRowLine(todo.startError.orEmpty())
        else if (cut?.invalid == true) cut.reason.text() else interruptedWhy(lead?.turnError)
    val retrying = TasksStore.retryKey(todo.id) in taskBusy
    Column(Modifier.fillMaxWidth().clip(RoundedCornerShape(Tokens.Radius.card)).background(palette.danger.tint)
        .testTag(if (failed) "assistant-tray-failed" else "assistant-tray-interrupted")) {
        JRow(todo.title, subtitle = why.takeIf { it.isNotBlank() }, subtitleLines = if (cut?.invalid == true) Int.MAX_VALUE else 2,
            onClick = { openTask(host, todo) },
            leading = { JIcon(PhIcons.WarningCircle, decorative = true, size = Tokens.Size.iconXS, tint = palette.danger.dot) },
            trailing = {
                Text((if (cut?.invalid == true) CoreText.of(CoreText.Key.ApiConversationInvalidLabel)
                    else (if (failed) TaskState.Failed else TaskState.Interrupted).label).text(),
                    style = PersonaTheme.type.micro, color = palette.ink, maxLines = 1)
            })
        if (failed && failedTask != null) TaskShellQuestion(todo, failedTask, host.tasks,
            Modifier.padding(horizontal = Tokens.Space.s, vertical = Tokens.Space.xs))
        val actions: @Composable () -> Unit = {
            if (failed) {
                if (instead != null) JButton(
                    stringResource(persona.core.designsystem.R.string.designsystem_use_launcher_instead, instead),
                    { host.tasks.retryTaskOnLauncher(todo, instead, host.onError) },
                    modifier = Modifier.testTag("assistant-tray-retry-launcher"),
                    size = JButtonSize.Small,
                    icon = PersonaIcons.retry,
                    enabled = enabled && !retrying,
                    loading = retrying,
                )
                JButton(stringResource(R.string.chat_tasks_retry), { host.tasks.retryTask(todo, host.onError) },
                    kind = if (instead == null) JButtonKind.Primary else JButtonKind.Secondary,
                    size = JButtonSize.Small, enabled = enabled, loading = retrying, modifier = Modifier.testTag("assistant-tray-retry"))
                TaskRemoveButton(todo, host, enabled = enabled,
                    modifier = Modifier.testTag("assistant-tray-remove"))
            } else if (cut?.canContinue != false) {
                JButton(stringResource(R.string.chat_tasks_continue), { host.tasks.retryTask(todo, host.onError) },
                    size = JButtonSize.Small, enabled = enabled, loading = retrying, modifier = Modifier.testTag("assistant-tray-continue"))
            }
        }
        val actionModifier = Modifier.padding(start = Tokens.Space.m, end = Tokens.Space.s, bottom = Tokens.Space.s)
        if (instead == null) Row(actionModifier, horizontalArrangement = Arrangement.spacedBy(Tokens.Space.s)) { actions() }
        else FlowRow(actionModifier, horizontalArrangement = Arrangement.spacedBy(Tokens.Space.s),
            verticalArrangement = Arrangement.spacedBy(Tokens.Space.s)) { actions() }
    }
}

/**
 * A row of Finished (#10922): a task the conversation handed out that finished in the last 24 hours, with what it did.
 * One nobody has opened since it finished ([FinishedEntry.fresh], the To-dos page's Just finished) is new: the Just
 * finished dot and word in Unread's green, as the Agents list draws it (#9786); a seen one the done check and Done.
 * Opening it opens the task and, while it is new, marks it seen where the hub keeps the mark: it stays, as a seen row.
 */
@Composable
private fun FinishedRow(entry: FinishedEntry, host: AssistantTaskHost, feed: List<FeedItem>, sessions: Map<SessionKey, Session>,
    scope: kotlinx.coroutines.CoroutineScope, onDismiss: () -> Unit) {
    val palette = PersonaTheme.palette
    val todo = entry.todo
    val lead = host.tasks.lead(todo, sessions.values.toList())
    val summary = finishedSummary(todo, feed, lead)
    val unseen = palette.status(Status.Unread)
    JRow(todo.title, subtitle = summary, subtitleLines = 2, onClick = {
        openTask(host, todo)
        if (entry.fresh && host.tasks.features?.value?.contains("todo_seen") == true) scope.launch {
            try {
                val placed = todo.triage({ sessions[it] }, System.currentTimeMillis())
                if (todo.showsJustFinished(placed, System.currentTimeMillis())) host.tasks.setTodoSeen(todo.id, true, after = placed.last)
            } catch (e: CancellationException) {
                throw e
            } catch (_: Throwable) {
            }
        }
    }, modifier = Modifier.testTag(if (entry.fresh) "assistant-finished-row-new" else "assistant-finished-row"), leading = {
        if (entry.fresh) {
            Box(Modifier.size(Tokens.Size.iconXS), contentAlignment = Alignment.Center) {
                JStatusDot(Status.Unread, size = AssistantTrayTokens.markSize)
            }
        } else JIcon(PersonaIcons.done, decorative = true, size = Tokens.Size.iconXS, tint = palette.positive)
    }, trailing = {
        Row(verticalAlignment = Alignment.CenterVertically) {
            Text(if (entry.fresh) CoreText.of(CoreText.Key.StateJustFinished).text() else stringResource(R.string.chat_tray_finished_done),
                style = PersonaTheme.type.micro, color = if (entry.fresh) unseen.text else palette.ink3, maxLines = 1)
            JIconButton(
                icon = PersonaIcons.close,
                contentDescription = stringResource(R.string.chat_tray_finished_remove, todo.title),
                onClick = onDismiss,
                raised = false,
                tint = palette.ink3,
            )
        }
    })
}
