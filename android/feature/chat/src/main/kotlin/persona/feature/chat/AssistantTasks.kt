package persona.feature.chat

import androidx.compose.animation.animateContentSize
import androidx.compose.animation.core.animateFloatAsState
import androidx.compose.animation.core.snap
import androidx.compose.animation.core.tween
import persona.core.designsystem.text
import persona.core.designsystem.stableAlpha
import androidx.compose.foundation.text.selection.SelectionContainer
import androidx.compose.runtime.saveable.rememberSaveable
import androidx.compose.ui.draw.rotate
import androidx.compose.ui.platform.testTag
import androidx.compose.ui.semantics.semantics
import androidx.compose.ui.semantics.stateDescription
import androidx.compose.foundation.background
import androidx.compose.foundation.text.BasicTextField
import androidx.compose.foundation.clickable
import androidx.compose.foundation.horizontalScroll
import androidx.compose.foundation.layout.Arrangement
import androidx.compose.foundation.layout.Column
import androidx.compose.foundation.layout.Row
import androidx.compose.foundation.layout.Spacer
import androidx.compose.foundation.layout.fillMaxHeight
import androidx.compose.foundation.layout.fillMaxWidth
import androidx.compose.foundation.layout.height
import androidx.compose.foundation.layout.width
import androidx.compose.foundation.layout.padding
import androidx.compose.foundation.rememberScrollState
import androidx.compose.foundation.shape.CircleShape
import androidx.compose.material3.Checkbox
import androidx.compose.material3.HorizontalDivider
import androidx.compose.material3.Text
import androidx.compose.runtime.Composable
import androidx.compose.runtime.compositionLocalOf
import androidx.compose.runtime.getValue
import androidx.compose.runtime.mutableStateOf
import androidx.compose.runtime.remember
import androidx.compose.runtime.rememberCoroutineScope
import androidx.compose.runtime.setValue
import androidx.compose.ui.Alignment
import androidx.compose.ui.Modifier
import androidx.compose.ui.draw.clip
import androidx.compose.ui.graphics.SolidColor
import androidx.compose.ui.text.style.TextOverflow
import androidx.lifecycle.compose.collectAsStateWithLifecycle
import kotlinx.coroutines.launch
import androidx.compose.ui.res.pluralStringResource
import androidx.compose.ui.res.stringResource
import persona.core.designsystem.LocalizedFormats
import persona.core.designsystem.currentLocale
import java.time.Instant
import java.time.LocalDate
import java.time.ZoneId
import kotlinx.serialization.json.JsonArray
import kotlinx.serialization.json.JsonObject
import kotlinx.serialization.json.JsonPrimitive
import kotlinx.serialization.json.contentOrNull
import persona.core.contracts.AgentState
import persona.core.contracts.FeedItem
import persona.core.contracts.Interaction
import persona.core.contracts.PlanTask
import persona.core.contracts.Session
import persona.core.contracts.SessionKey
import persona.core.contracts.TaskPlan
import persona.core.contracts.Todo
import persona.core.contracts.draftPlaceholder
import persona.core.contracts.parseTime
import persona.core.designsystem.DayLine
import persona.core.designsystem.JButton
import persona.core.designsystem.JButtonKind
import persona.core.designsystem.JButtonSize
import persona.core.designsystem.JCard
import persona.core.designsystem.JChip
import persona.core.designsystem.JIcon
import persona.core.designsystem.JStatusDot
import persona.core.designsystem.PersonaTheme
import persona.core.designsystem.Status
import persona.core.designsystem.Tokens
import persona.core.designsystem.WorkflowIcon
import persona.core.designsystem.rememberCopy
import persona.core.designsystem.rememberOpenEdge
import persona.core.designsystem.startFailureCodeLine
import persona.core.designsystem.unfolding
import persona.core.domain.sort.WorkflowSummary
import persona.core.designsystem.icons.PhIcon
import persona.core.designsystem.icons.PhIcons
import persona.core.domain.tasks.AssistantExtra
import persona.core.domain.tasks.AssistantLines
import persona.core.domain.tasks.orphanedLine
import persona.core.domain.tasks.QuickResult
import persona.core.domain.tasks.QuickResultUndo
import persona.core.domain.tasks.Interruption
import persona.core.domain.tasks.InterruptBatch
import persona.core.domain.tasks.InterruptLook
import persona.core.domain.tasks.InterruptResolution
import persona.core.domain.tasks.TaskNow
import persona.core.domain.tasks.TaskState
import persona.core.domain.tasks.indexPendingCards
import persona.core.domain.tasks.effectiveDoneAt
import persona.core.domain.tasks.hasPriorAgentRound
import persona.core.domain.tasks.isSupervisorHandling
import persona.core.domain.tasks.ownerPendingCards
import persona.core.domain.tasks.todoAgentState
import persona.core.domain.tasks.prerequisiteWait
import persona.core.domain.tasks.receiptState
import persona.core.domain.tasks.receiptTitle
import persona.core.domain.lines.ApiErrorInfo
import persona.core.domain.tasks.TasksStore
import persona.core.domain.tasks.SentToAgents
import persona.core.domain.tasks.interrupting
import persona.core.domain.tasks.sentByPersona
import persona.core.domain.tasks.isRemovable
import persona.core.domain.answer.askLine
import persona.core.domain.answer.firstBySession
import persona.core.domain.answer.waitingCard

// The unified entry in the assistant's conversation (docs/assistant/unified-entry.md; iOS Views/Assistant/Tasks, web
// views/assistant/Tasks.tsx): the lines the assistant's host adds — plan cards, task cards, receipts, answered lines,
// routed bubbles and Persona's folded messages to agents, the "Today" card, message cards, quick results, day lines — and the dock and route chip above the composer.

/** What the assistant's chat needs to draw its tasks: the store, the sessions, and how to open an agent's chat. */
internal class AssistantTaskHost(
    val tasks: TasksStore,
    val conversation: String,
    val sessions: List<Session>,
    val machineName: (String) -> String,
    /** Opens an agent's whole page (leaves the conversation). */
    val onOpen: (SessionKey) -> Unit,
    val onError: (Throwable) -> Unit,
    val say: (String) -> Unit,
    /** What is open over the conversation (a task's detail, "All"); kept by the chat page. */
    val sheet: androidx.compose.runtime.MutableState<TaskSheet?> = mutableStateOf(null),
    /** The hub's computers, for "Edit"'s computer. */
    val machines: List<persona.core.contracts.Machine> = emptyList(),
    /** The cards waiting for an answer: a waiting task says what its agent's card asks (#3964). */
    val pending: List<persona.core.contracts.Interaction> = emptyList(),
    /** Original records remain inspectable from Progress, never discarded by the conversation projection. */
    val backgroundRecords: List<persona.core.domain.lines.ChatLine> = emptyList(),
    val onOpenBackground: (() -> Unit)? = null,
    /** The conversation's own manager (its session row), for plan and Brief writes; null: not known. */
    val manager: String? = null,
    /** Opens the settings page a briefing's recommended mechanism is turned on at; null: its rows have no button. */
    val onOpenSetup: ((persona.core.contracts.BriefSetupPage) -> Unit)? = null,
    /** Plan & decision second-opinion API for this hub group; null when read-only or unavailable. */
    val review: persona.core.contracts.api.ReviewApi? = null,
    val collaborationRolesEnabled: Boolean = false,
    /** Opens an Agent session's terminal (e.g. from a blocked decision round); null when unavailable. */
    val onOpenTerminal: ((SessionKey) -> Unit)? = null,
    /**
     * Quotes a decision into another assistant conversation's composer and opens it without sending (Ask in direction
     * chat, #33365). The host resolves the target session's computer and navigation; null when the surface cannot.
     */
    val onAskDecisionInChat: ((targetSessionId: String, quote: String) -> Unit)? = null,
) {
    /** Each session's first card ([firstBySession]). */
    val cards: Map<SessionKey, persona.core.contracts.Interaction> by lazy { pending.ownerPendingCards().firstBySession() }
}

internal fun TaskState.status(): Status = when (this) {
    TaskState.NeedsYou, TaskState.Interrupted -> Status.NeedsYou
    TaskState.Working, TaskState.NotStarted -> Status.Working
    TaskState.Unread -> Status.Unread
    TaskState.Followup -> Status.Idle
    TaskState.Done -> Status.Offline
    TaskState.Failed -> Status.NeedsYou // red, as the web's "Didn't start"
}

@Composable
internal fun TaskMark(state: TaskState) {
    if (state == TaskState.Failed || state == TaskState.Interrupted) {
        JIcon(PhIcons.WarningCircle, decorative = true, size = Tokens.Space.l, tint = PersonaTheme.palette.danger.dot)
    } else if (state == TaskState.Done || state == TaskState.Unread) {
        JIcon(PhIcons.CheckCircle, decorative = true, size = Tokens.Space.l,
            tint = if (state == TaskState.Done) PersonaTheme.palette.ink3 else PersonaTheme.palette.positive)
    } else JStatusDot(state.status())
}

internal fun Todo.place(host: AssistantTaskHost, lead: Session?): String = buildList {
    val a = activeAgents.firstOrNull() ?: agents.firstOrNull()
    if (a != null) {
        add(host.machineName(a.machineId))
        persona.core.contracts.compactFolderName(a.cwd).takeIf(String::isNotBlank)?.let(::add)
    }
    lead?.agentLabel?.let(::add)
}.joinToString(" · ")

@Composable
private fun since(iso: String?, now: Instant = Instant.now()): String? {
    val t = AssistantLines.time(iso) ?: return null
    val m = ((now.toEpochMilli() - t.toEpochMilli()) / 60_000).coerceAtLeast(0)
    return when {
        m < 1 -> stringResource(R.string.chat_tasks_since_just_started)
        m < 60 -> stringResource(R.string.chat_tasks_since_minutes, m)
        m % 60 == 0L -> stringResource(R.string.chat_tasks_since_hours, m / 60)
        else -> stringResource(R.string.chat_tasks_since_hours_minutes, m / 60, m % 60)
    }
}

/** A tap on a task anywhere in the conversation: its detail rises over it (iOS TaskDetailSheet), even before it has an agent. */
internal fun openTask(host: AssistantTaskHost, todo: Todo) {
    host.sheet.value = TaskSheet.Task(todo.id)
}

/** One of the host's lines in the conversation. */
@Composable
internal fun AssistantExtraLine(payload: Any, host: AssistantTaskHost?) {
    if (host == null) return
    when (payload) {
        is AssistantExtra.Day -> DayLine(payload.date)
        is AssistantExtra.Quick -> QuickResultLine(payload.result, host)
        is AssistantExtra.Feed -> FeedLine(payload.item, host)
        is persona.core.domain.tasks.DispatchHint -> DispatchHandoffCards(payload, host)
    }
}

@Composable
private fun FeedLine(item: FeedItem, host: AssistantTaskHost) {
    val todos by host.tasks.todos.collectAsStateWithLifecycle()
    val plans by host.tasks.plans.collectAsStateWithLifecycle()
    val later by host.tasks.later.collectAsStateWithLifecycle()
    val title = todos.firstOrNull { it.id == item.ref }?.title ?: stringResource(R.string.chat_tasks_default_title)
    // Glass draws the records as iOS's new conversation layout does (#4339 C13); Brief and Board keep their looks.
    val glass = PersonaTheme.style == persona.core.designsystem.AppStyle.Glass
    val openTodo = todos.firstOrNull { it.id == item.ref }?.let { todo -> { openTask(host, todo) } }
    // The transcript hosts this row in a Box (`ChatSearchHighlight`). Two composables emitted here would occupy the
    // same place. iOS `FeedLine` case `.routed` draws only the message (TaskViews.swift). A newly started Agent is not
    // that line: `HandoffCardView` is an inbox write-back (`item.handoffCard`, kind `inboxSuggestion`), and
    // `DispatchHandoffCards` names a plan or task item's Agents linked within two minutes of the first
    // (DispatchHandoffCard.swift: a later Agent is not on this hand-off). This message's Agent is that later one, so
    // it stays under the message. The gap is iOS's between hand-off cards (`VStack` spacing `Theme.Space.s`).
    // `spacedBy` adds nothing around a single child, so every other row stays as it was.
    Column(verticalArrangement = Arrangement.spacedBy(Tokens.Space.s)) {
        when (item.kind) {
            "plan" -> (item.ref?.let { plans[it] } ?: item.plan)?.let { PlanCard(it, host) }
            "task" -> todos.firstOrNull { it.id == item.ref }?.let { todo ->
                val today = AssistantLines.time(item.at)?.atZone(ZoneId.systemDefault())?.toLocalDate() == LocalDate.now()
                if (today) TaskCard(todo, host, todos) else TaskLine(todo, host)
            }
            "answered" -> AnsweredLine(item, title, todos.firstOrNull { it.id == item.ref }?.let { todo -> { openTask(host, todo) } })
            "receipt" -> ReceiptCard(item, host, todos)
            // The entry names its task itself (#5084): a review drawn in the conversation says which task even when the
            // list no longer has it (then there is nothing to open).
            "review" -> ReviewLine(item, todos.firstOrNull { it.id == item.ref }?.title ?: item.field("title")?.takeIf(String::isNotBlank) ?: title,
                todos.firstOrNull { it.id == item.ref }?.let { todo -> { openTask(host, todo) } })
            "report" -> if (glass) ReportExchange(item, title, openTodo) else ReportCard(item, title, openTodo)
            // Persona's own message to the task's agent is folded, never the user's bubble (#1542, #1623).
            // Hub-relayed answers to decision/conclusion/acceptance cards render as a compact expandable capsule (#19825).
            "routed" -> when {
                item.sentByPersona -> if (glass) RoutedExchange(item, title, openTodo) else SentLine(item, title, openTodo)
                item.relayedAnswer -> AnsweredLine(item, title, openTodo)
                glass -> UserRoutedExchange(item, title)
                else -> Column(Modifier.fillMaxWidth().padding(start = Tokens.Space.xxl).testTag("routed-owner"), horizontalAlignment = Alignment.End,
                    verticalArrangement = Arrangement.spacedBy(Tokens.Space.xs)) {
                    Text(stringResource(R.string.chat_tasks_routed_to, title), style = PersonaTheme.type.caption, color = PersonaTheme.palette.accent, maxLines = 1)
                    Text(item.field("text").orEmpty(), Modifier.clip(PersonaTheme.shapes.controlShape).background(PersonaTheme.palette.surfaceStrong)
                        .padding(horizontal = Tokens.Space.m, vertical = Tokens.Space.s), style = PersonaTheme.type.body, color = PersonaTheme.palette.ink)
                }
            }
            "today" -> TodayCard(item, host, todos)
            "brief" -> BriefCard(item, host)
            "message" -> if (item.ref != null && item.id !in later) MessageCard(item, host, todos)
            // A live card: drawn where it was created, as the hub's latest version of it (docs/assistant/assistant-views.md "Live cards").
            "view" -> item.ref?.let { id -> persona.core.designsystem.LocalViewBlocks.current?.live?.invoke(id) }
            "notice" -> NoticeLine(item)
        }
        if (item.kind == "routed" && !item.sentByPersona && !item.field("new_agent").isNullOrBlank())
            NewAgentHandoff(item, title, todos.firstOrNull { it.id == item.ref }, host)
    }
}

/**
 * A card of a task's agent the user dealt with (`answered`), or a hub-relayed decision/conclusion/acceptance answer
 * (`routed` with `relay == "answer"`, #19825), kept as a line "✓ task · answer". Tap it for the full details (every
 * question with its answer for `answered`, or the full relayed prompt text for `routed`), selectable, and again to fold
 * it; the task's name opens the task.
 */
@Composable
internal fun AnsweredLine(item: FeedItem, title: String, onOpenTask: (() -> Unit)?) {
    var open by rememberSaveable(item.id) { mutableStateOf(false) }
    val edge = rememberOpenEdge(item.id)
    val revealing = edge.revealing(open)
    val relay = item.relayedAnswer
    val (items, summary) = remember(item) {
        if (relay) {
            val detail = item.relayedAnswerDetail()?.let { listOf(persona.core.contracts.AnsweredItem(question = "", answer = it)) }.orEmpty()
            detail to item.relayedAnswerSummary()
        } else {
            item.answeredItems() to item.field("answer")
        }
    }
    val expandable = items.isNotEmpty()
    val shape = if (open) PersonaTheme.shapes.cardShape else CircleShape
    val toggleLabel = stringResource(if (open) R.string.chat_tasks_collapse else R.string.chat_tasks_expand)
    val toggleState = stringResource(if (open) R.string.chat_tasks_expanded else R.string.chat_tasks_collapsed)
    val openTaskLabel = stringResource(R.string.chat_tasks_open_task)
    // Opened answers fade in place (iOS AnsweredLine, TaskViews.swift:587, ChatPin.swift:707-726). The same on iPhone and iPad.
    Column(Modifier.then(if (open) Modifier.fillMaxWidth() else Modifier)
        .then(if (relay) Modifier.testTag("relayed-answer-line") else Modifier)
        .clip(shape).background(PersonaTheme.palette.surfaceStrong)) {
        Row(Modifier.then(if (expandable) Modifier.clickable(onClickLabel = toggleLabel) { open = !open } else Modifier)
            .semantics { if (expandable) stateDescription = toggleState }
            .padding(horizontal = Tokens.Space.m, vertical = Tokens.Space.xs),
            verticalAlignment = Alignment.CenterVertically, horizontalArrangement = Arrangement.spacedBy(Tokens.Space.xs)) {
            JIcon(PhIcons.Check, decorative = true, size = Tokens.Space.m, tint = PersonaTheme.palette.ink2)
            Text(title, (if (onOpenTask != null) Modifier.clickable(onClickLabel = openTaskLabel, onClick = onOpenTask) else Modifier)
                .weight(1f, fill = false), style = PersonaTheme.type.caption, color = PersonaTheme.palette.ink2,
                maxLines = 1, overflow = TextOverflow.Ellipsis)
            Text("· ${summary ?: stringResource(R.string.chat_tasks_answered_default)}", Modifier.weight(1f, fill = false), style = PersonaTheme.type.caption,
                color = PersonaTheme.palette.ink2, maxLines = 1, overflow = TextOverflow.Ellipsis)
            if (expandable) JIcon(PhIcons.CaretRight, decorative = true, size = Tokens.Space.m, tint = PersonaTheme.palette.ink3,
                modifier = Modifier.rotate(if (open) 90f else 0f))
        }
        if (open) SelectionContainer {
            Column(Modifier.unfolding(revealing).fillMaxWidth().padding(start = Tokens.Space.m, end = Tokens.Space.m, bottom = Tokens.Space.m)
                .testTag("answered-detail"), verticalArrangement = Arrangement.spacedBy(Tokens.Space.m)) {
                items.forEach { qa ->
                    Column(verticalArrangement = Arrangement.spacedBy(Tokens.Space.xxs)) {
                        if (qa.question.isNotEmpty()) Text(qa.question, style = PersonaTheme.type.caption, color = PersonaTheme.palette.ink3)
                        if (qa.answer.isNotEmpty()) Text(qa.answer, style = PersonaTheme.type.callout, color = PersonaTheme.palette.ink)
                    }
                }
            }
        }
    }
}

// ── what Persona sent to its tasks' agents (#1542, #1623; web views/assistant/Sent.tsx, iOS SentViews.swift) ──

/** "Sent to “task”", or "Stopped “task” and sent" when Persona cut in first. */
@Composable
private fun sentTitle(item: FeedItem, title: String): String =
    stringResource(if (item.interrupting) R.string.chat_tasks_sent_interrupting else R.string.chat_tasks_sent_to, title)

/**
 * One of Persona's messages to a task's agent in the conversation: a capsule on the left like the answered line, with its
 * mark (a stop when Persona cut in first), where it went (tap: the task) and the first line. A tap opens the whole text,
 * selectable, with Copy, and again folds it.
 */
@Composable
internal fun SentLine(item: FeedItem, title: String, onOpenTask: (() -> Unit)?) {
    var open by rememberSaveable(item.id) { mutableStateOf(false) }
    val edge = rememberOpenEdge(item.id)
    val revealing = edge.revealing(open)
    val text = item.field("text").orEmpty()
    val first = remember(text) { SentToAgents.firstLine(text) }
    val shape = if (open) PersonaTheme.shapes.cardShape else CircleShape
    val toggleLabel = stringResource(if (open) R.string.chat_tasks_collapse else R.string.chat_tasks_expand)
    val toggleState = stringResource(if (open) R.string.chat_tasks_expanded else R.string.chat_tasks_collapsed)
    // Brief and Board keep AgentSentLine, which fades its text (SentViews.swift:30, ChatPin.swift:707-726).
    // iPhone assistant chats use the new layout and draw RoutedExchange instead, which has no .unfolding (AgentExchange.swift:29, ChatLayout.swift:39-40).
    Column(Modifier.then(if (open) Modifier.fillMaxWidth() else Modifier).clip(shape).background(PersonaTheme.palette.surfaceStrong)
        .testTag("sent-line")) {
        Row(Modifier.clickable(onClickLabel = toggleLabel) { open = !open }.semantics { stateDescription = toggleState }
            .padding(horizontal = Tokens.Space.m, vertical = Tokens.Space.xs),
            verticalAlignment = Alignment.CenterVertically, horizontalArrangement = Arrangement.spacedBy(Tokens.Space.xs)) {
            JIcon(if (item.interrupting) PhIcons.Stop else PhIcons.PaperPlaneTilt, decorative = true, size = Tokens.Space.m,
                tint = PersonaTheme.palette.ink2)
            Text(sentTitle(item, title), (if (onOpenTask != null) Modifier.clickable(onClickLabel = stringResource(R.string.chat_tasks_open_task),
                onClick = onOpenTask) else Modifier).weight(1f, fill = false), style = PersonaTheme.type.caption,
                color = PersonaTheme.palette.ink2, maxLines = 1, overflow = TextOverflow.Ellipsis)
            if (first.isNotEmpty()) Text("· $first", Modifier.weight(1f, fill = false), style = PersonaTheme.type.caption,
                color = PersonaTheme.palette.ink2, maxLines = 1, overflow = TextOverflow.Ellipsis)
            JIcon(PhIcons.CaretRight, decorative = true, size = Tokens.Space.m, tint = PersonaTheme.palette.ink3,
                modifier = Modifier.rotate(if (open) 90f else 0f))
        }
        if (open) SentText(text, Modifier.unfolding(revealing).padding(start = Tokens.Space.m, end = Tokens.Space.m, bottom = Tokens.Space.m))
    }
}

/** The whole text Persona sent, newlines kept and selectable, with Copy under it. */
@Composable
private fun SentText(text: String, modifier: Modifier = Modifier) {
    val copy = rememberCopy()
    Column(modifier.fillMaxWidth().testTag("sent-detail"), verticalArrangement = Arrangement.spacedBy(Tokens.Space.s)) {
        SelectionContainer { Text(text, style = PersonaTheme.type.callout, color = PersonaTheme.palette.ink) }
        JButton(stringResource(R.string.chat_menu_copy), { copy(text, null) },
            kind = JButtonKind.Quiet, size = JButtonSize.Small, icon = PhIcons.Copy)
    }
}

/**
 * On a task's card: what Persona sent to its agent, "N instructions sent"; a tap lists them (time and first line), and a
 * tap on one opens its whole text. Nothing when it sent none (a task the user started from a plan). Taps stay here: they
 * don't open the task as the rest of the card does.
 */
@Composable
private fun TaskSentList(todoId: String, host: AssistantTaskHost) {
    val feeds by host.tasks.feeds.collectAsStateWithLifecycle()
    val feed = feeds[host.conversation].orEmpty()
    val sent = remember(feed, todoId) { SentToAgents.sent(feed, todoId) }
    if (sent.isEmpty()) return
    TaskSentRows(sent)
}

/** [TaskSentList]'s rows, for the list it was given. */
@Composable
internal fun TaskSentRows(sent: List<FeedItem>) {
    var open by rememberSaveable(sent.first().id) { mutableStateOf(false) }
    var shown by rememberSaveable(sent.first().id) { mutableStateOf<String?>(null) }
    val toggleState = stringResource(if (open) R.string.chat_tasks_expanded else R.string.chat_tasks_collapsed)
    Column(verticalArrangement = Arrangement.spacedBy(Tokens.Space.xs)) {
        Row(Modifier.clip(PersonaTheme.shapes.controlShape).clickable { open = !open }.semantics { stateDescription = toggleState }
            .padding(vertical = Tokens.Space.xxs).testTag("task-sent"),
            verticalAlignment = Alignment.CenterVertically, horizontalArrangement = Arrangement.spacedBy(Tokens.Space.xs)) {
            JIcon(PhIcons.PaperPlaneTilt, decorative = true, size = Tokens.Space.m, tint = PersonaTheme.palette.ink2)
            Text(pluralStringResource(R.plurals.chat_tasks_sent_count, sent.size, sent.size), style = PersonaTheme.type.caption,
                color = PersonaTheme.palette.ink2, maxLines = 1)
            JIcon(PhIcons.CaretRight, decorative = true, size = Tokens.Space.m, tint = PersonaTheme.palette.ink3,
                modifier = Modifier.rotate(if (open) 90f else 0f))
        }
        if (open) sent.forEach { item -> TaskSentEntry(item, shown == item.id) { shown = if (shown == item.id) null else item.id } }
    }
}

/**
 * One instruction Persona sent: its time and first line, and the whole text when opened.
 * iOS removed `TaskSentList` (#5569), so this row is not `.unfolding`. It keeps the size change it had.
 */
@Composable
private fun TaskSentEntry(item: FeedItem, open: Boolean, onToggle: () -> Unit) {
    val text = item.field("text").orEmpty()
    val locale = currentLocale
    Column(Modifier.fillMaxWidth().clip(PersonaTheme.shapes.controlShape).background(PersonaTheme.palette.surfaceStrong)
        .animateContentSize().testTag("task-sent-entry")) {
        Row(Modifier.fillMaxWidth().clickable(onClick = onToggle)
            .padding(horizontal = Tokens.Space.m, vertical = Tokens.Space.xs),
            verticalAlignment = Alignment.CenterVertically, horizontalArrangement = Arrangement.spacedBy(Tokens.Space.s)) {
            AssistantLines.time(item.at)?.let { Text(LocalizedFormats.format(it, LocalizedFormats.TIME, locale),
                style = PersonaTheme.type.caption, color = PersonaTheme.palette.ink3, maxLines = 1) }
            if (item.interrupting) JIcon(PhIcons.Stop, decorative = true, size = Tokens.Space.m, tint = PersonaTheme.palette.ink2)
            Text(SentToAgents.firstLine(text), Modifier.weight(1f), style = PersonaTheme.type.callout, color = PersonaTheme.palette.ink,
                maxLines = 1, overflow = TextOverflow.Ellipsis)
            JIcon(PhIcons.CaretRight, decorative = true, size = Tokens.Space.m, tint = PersonaTheme.palette.ink3,
                modifier = Modifier.rotate(if (open) 90f else 0f))
        }
        if (open) SentText(text, Modifier.padding(start = Tokens.Space.m, end = Tokens.Space.m, bottom = Tokens.Space.m))
    }
}

/** An agent's report to Persona keeps its full text and inline links, without a separate evidence list. */
@Composable
private fun ReportCard(item: FeedItem, title: String, onOpenTask: (() -> Unit)?) {
    JCard(Modifier.testTag("report-card"), padding = Tokens.Space.m) {
        Column(verticalArrangement = Arrangement.spacedBy(Tokens.Space.s)) {
            Text(title, (if (onOpenTask != null) Modifier.clickable(onClickLabel = stringResource(R.string.chat_tasks_open_task),
                onClick = onOpenTask) else Modifier), style = PersonaTheme.type.caption, color = PersonaTheme.palette.ink2,
                maxLines = 1, overflow = TextOverflow.Ellipsis)
            SelectionContainer {
                Text(messageLinkAnnotations(item.field("text").orEmpty()), Modifier.testTag("report-body"),
                    style = PersonaTheme.type.callout, color = PersonaTheme.palette.ink)
            }
        }
    }
}

// ── plans ──

/** How a planned task's agent asks before it acts, by its permission mode. */
@Composable
internal fun permissionLabel(mode: String?): String = when (mode ?: "default") {
    "acceptEdits" -> stringResource(R.string.chat_tasks_permission_accept_edits)
    "plan" -> stringResource(R.string.chat_tasks_permission_plan)
    "auto" -> stringResource(R.string.chat_tasks_permission_auto)
    "bypassPermissions" -> stringResource(R.string.chat_tasks_permission_bypass)
    "default" -> stringResource(R.string.chat_tasks_permission_default)
    else -> mode.orEmpty()
}

/**
 * What a planned task runs on: its explicit model's short name wins; otherwise its Agent preset, with its launcher when
 * present; otherwise the existing launcher / default label. The Edit sheet's model field keeps the raw value and leaves
 * the task's tier data untouched.
 */
@Composable
internal fun planModelLabel(task: persona.core.contracts.PlanTask): String {
    task.model?.takeIf(String::isNotBlank)?.let { return persona.core.domain.modelShortName(it) }
    task.tier?.takeIf(String::isNotBlank)?.let { tier ->
        val preset = stringResource(R.string.chat_tasks_preset, tier)
        val launcher = task.launcher?.takeIf(String::isNotBlank)?.let { persona.core.domain.modelShortName(it) }.orEmpty()
        return if (launcher.isEmpty()) preset else stringResource(R.string.chat_tasks_launcher_preset, launcher, preset)
    }
    return persona.core.domain.modelShortName(task.launcher).ifEmpty { stringResource(R.string.chat_tasks_default_model) }
}

/**
 * A plan as the conversation or a sheet draws it: the store's latest of it ([given] until it knows the plan), so a card left
 * open on the screen follows the plan to started or dismissed instead of offering Start again.
 */
@Composable
internal fun PlanCard(given: TaskPlan, host: AssistantTaskHost) {
    val plans by host.tasks.plans.collectAsStateWithLifecycle()
    val plan = plans[given.id] ?: given
    val busy by host.tasks.busy.collectAsStateWithLifecycle()
    var remember by remember(plan.id) { mutableStateOf(false) }
    var editing by remember(plan.id) { mutableStateOf(false) }
    val perm = rememberPlanPermissionController(plan, host)
    val isBusy = plan.id in busy
    val (readyCount, blockedCount) = perm.counts
    val partialMode = perm.enabled && perm.review != null && readyCount > 0 && blockedCount > 0
    val allBlocked = perm.enabled && perm.review != null && readyCount == 0 && blockedCount > 0
    val previewReady = !perm.enabled || (!perm.loading && perm.review != null && !perm.loadError && !perm.changedNotice)
    // Glass draws iOS's `PlanCard` (#4339 C13, `GlassPlanCard`); Brief and Board keep their card.
    val glass = PersonaTheme.style == persona.core.designsystem.AppStyle.Glass
    if (!plan.isPendingStart) {
        Column(verticalArrangement = Arrangement.spacedBy(Tokens.Space.xs)) {
            val failed = plan.tasks.filter { it.error != null }
            when {
                plan.state == "started" -> PlanStartedHeading(plan.tasks.size, failed.size)
                glass -> GlassPlanNotStarted(plan.tasks.size)
                else -> Text(pluralStringResource(R.plurals.chat_tasks_plan_dismissed, plan.tasks.size, plan.tasks.size),
                    style = PersonaTheme.type.callout, color = PersonaTheme.palette.ink2)
            }
            failed.forEach {
                Text(stringResource(R.string.chat_tasks_plan_task_failed, it.title, planFailureReason(it)),
                    style = PersonaTheme.type.caption, color = PersonaTheme.palette.danger.text)
            }
            // what Always made on this plan's suggested rule stays with it once it is started
            RuleSuggestionLine("plan:${plan.id}", null, host.tasks, host.onError, host.manager)
        }
        return
    }
    // The rule the plan suggests after three Starts of its kind sits under the card (#4929).
    Column(verticalArrangement = Arrangement.spacedBy(Tokens.Space.s)) {
        if (glass) GlassPlanCard(plan, host, remember, { remember = it }, isBusy, { editing = true }, perm)
        else JCard(Modifier.testTag("plan-card-${plan.id}")) {
            Column(verticalArrangement = Arrangement.spacedBy(Tokens.Space.m)) {
                Text(
                    when {
                        plan.hasDeferredTasks -> stringResource(R.string.chat_plan_perm_deferred_heading, plan.pendingTaskCount)
                        plan.tasks.size > 1 -> pluralStringResource(R.plurals.chat_tasks_plan_split, plan.tasks.size, plan.tasks.size)
                        else -> stringResource(R.string.chat_tasks_plan_single)
                    },
                    style = PersonaTheme.type.caption,
                    color = PersonaTheme.palette.ink2,
                )
                PlanPermissionBanner(perm)
                plan.tasks.forEachIndexed { n, t ->
                    if (plan.hasDeferredTasks && t.permissionDeferred != true) return@forEachIndexed
                    if (n > 0) HorizontalDivider(color = PersonaTheme.palette.line)
                    Column(verticalArrangement = Arrangement.spacedBy(Tokens.Space.xs)) {
                        Text(if (plan.tasks.size > 1) "${n + 1}. ${t.title}" else t.title, style = PersonaTheme.type.headline, color = PersonaTheme.palette.ink)
                        Row(Modifier.horizontalScroll(rememberScrollState()), horizontalArrangement = Arrangement.spacedBy(Tokens.Space.xs)) {
                            JChip(host.machineName(t.machine), icon = PhIcons.Laptop)
                            JChip(t.project, icon = PhIcons.Folder)
                            JChip(planModelLabel(t), icon = PhIcons.Cpu)
                            if (perm.choiceFor(n) == null) {
                                JChip(if (t.readonly == true) stringResource(R.string.chat_tasks_read_only) else permissionLabel(t.permission), selected = t.readonly == true)
                            }
                            if (t.permissionDeferred == true) {
                                JChip(stringResource(R.string.chat_plan_perm_deferred_badge), status = Status.NeedsYou)
                            }
                        }
                        if (t.readonly != true) {
                            val pipelineSummary = planPipelineSummary(t.rolePipeline)
                            if (pipelineSummary.isNotEmpty()) {
                                Text(
                                    pipelineSummary,
                                    style = PersonaTheme.type.caption,
                                    color = PersonaTheme.palette.ink2,
                                    maxLines = 1,
                                    overflow = androidx.compose.ui.text.style.TextOverflow.Ellipsis,
                                    modifier = Modifier.testTag("plan-task-pipeline-$n"),
                                )
                            }
                        }
                        t.why?.takeIf(String::isNotBlank)?.let { Text(it, style = PersonaTheme.type.caption, color = PersonaTheme.palette.ink2) }
                        t.brief?.let { PlanTaskBrief(it, t.title) }
                        PlanTaskPermissionSection(perm, n, enabled = !isBusy)
                    }
                }
                if (allBlocked) {
                    Text(
                        stringResource(R.string.chat_plan_perm_all_blocked),
                        style = PersonaTheme.type.caption,
                        color = PersonaTheme.palette.danger.text,
                        modifier = Modifier.testTag("plan-perm-all-blocked"),
                    )
                }
                Row(Modifier.clickable { remember = !remember }, verticalAlignment = Alignment.CenterVertically) {
                    Checkbox(remember, { remember = it })
                    Text(stringResource(R.string.chat_tasks_plan_remember), style = PersonaTheme.type.callout, color = PersonaTheme.palette.ink2)
                }
                val startText = when {
                    partialMode -> stringResource(R.string.chat_plan_perm_start_ready_only, readyCount)
                    plan.hasDeferredTasks -> stringResource(R.string.chat_plan_perm_resume_button, plan.pendingTaskCount)
                    plan.tasks.size > 1 -> pluralStringResource(R.plurals.chat_tasks_plan_start_count, plan.tasks.size, plan.tasks.size)
                    else -> stringResource(R.string.chat_tasks_plan_start)
                }
                Row(horizontalArrangement = Arrangement.spacedBy(Tokens.Space.s)) {
                    JButton(
                        startText,
                        { perm.start(remember, startReadyOnly = partialMode) },
                        Modifier.weight(1f).testTag("plan-start-${plan.id}"),
                        size = JButtonSize.Medium,
                        enabled = !isBusy && previewReady && !allBlocked,
                        loading = isBusy,
                    )
                    JButton(stringResource(R.string.chat_plan_edit), { editing = true }, kind = JButtonKind.Secondary, size = JButtonSize.Medium,
                        enabled = !isBusy)
                    JButton(stringResource(R.string.chat_tasks_plan_dismiss), { host.tasks.dismissPlan(plan, host.onError, host.manager) }, kind = JButtonKind.Secondary, size = JButtonSize.Medium,
                        enabled = !isBusy)
                }
                PlanSecondOpinionSection(
                    plan = plan,
                    manager = host.manager,
                    reviewApi = host.review,
                    enabled = !isBusy,
                )
            }
        }
        RuleSuggestionLine("plan:${plan.id}", plan.suggestion, host.tasks, host.onError, host.manager, enabled = !isBusy)
    }
    // The sheet closes when the started plan comes back; a failed start leaves it open with its edits (#5312).
    if (editing) PlanEditSheet(
        plan = plan,
        host = host,
        onDismiss = { editing = false },
        starting = isBusy,
        previewOnly = perm.enabled,
    ) { edits ->
        if (perm.enabled) {
            perm.applyEdits(edits)
            editing = false
        } else {
            host.tasks.startPlan(plan, remember, host.onError, edits, host.manager)
        }
    }
}

/** A started plan's line: a check only when every Agent started, else how many did. */
@Composable
private fun PlanStartedHeading(total: Int, failed: Int) {
    val palette = PersonaTheme.palette
    if (failed == 0) {
        Text(pluralStringResource(R.plurals.chat_tasks_plan_started, total, total), Modifier.testTag("plan-started"),
            style = PersonaTheme.type.callout, color = palette.ink2)
        return
    }
    val none = failed >= total
    Row(Modifier.testTag(if (none) "plan-started-none" else "plan-started-partial"), verticalAlignment = Alignment.CenterVertically,
        horizontalArrangement = Arrangement.spacedBy(Tokens.Space.xs)) {
        JIcon(if (none) PhIcons.XCircle else PhIcons.WarningCircle, decorative = true, size = Tokens.Size.iconXS,
            tint = if (none) palette.danger.dot else palette.cautionText)
        Text(if (none) pluralStringResource(R.plurals.chat_tasks_plan_none_started, total, total)
            else pluralStringResource(R.plurals.chat_tasks_plan_partly_started, total, total - failed, total),
            style = PersonaTheme.type.callout, color = palette.ink2)
    }
}

/** Why one planned task did not start: its code's words, else a known cause's, else what the hub wrote. */
@Composable
private fun planFailureReason(task: PlanTask): String {
    // A blank reason from the hub says so instead of ending on the colon (#4498, iOS #4138).
    val raw = task.error.orEmpty().trim()
    return startFailureCodeLine(task.errorCode, task.errorArgs)
        ?: if (raw.isEmpty()) stringResource(R.string.chat_tasks_plan_reason_unknown) else startFailureWhy(raw) ?: raw
}

// ── tasks ──

@Composable
private fun TaskCard(todo: Todo, host: AssistantTaskHost, todos: List<Todo>) {
    val pendingCards = remember(host.pending) { indexPendingCards(host.pending) }
    val agents = host.tasks.agentsOf(todo, host.sessions)
    val state = host.tasks.stateOfAgents(todo, agents, host.pending)
    val lead = host.tasks.leadOfAgents(agents, host.pending)
    val supervisorHandling = todo.isSupervisorHandling(state, pendingCards)
    val busy by host.tasks.busy.collectAsStateWithLifecycle()
    val cut = if (host.tasks.isInterruptedAgents(todo, agents, host.pending)) {
        Interruption.of(lead) ?: agents.firstNotNullOfOrNull { Interruption.of(it) }
    } else null
    val progress = TaskNow.of(lead, lead?.agentState == AgentState.Working)
    val clock by rememberNow(30_000, state == TaskState.Working) // how long its step has gone on
    // what its agent's card asks while it waits for you (#3964)
    val card = if (state == TaskState.NeedsYou) todo.waitingCard(lead, host.cards) else null
    val asks = remember(card) { card?.askLine() }
    val prerequisiteWait = if (state == TaskState.NotStarted && todo.agents.isEmpty()) {
        todo.prerequisiteWait(remember(todos) { todos.associateBy { it.id } })
    } else null
    val now = when {
        state == TaskState.NeedsYou -> asks?.text() ?: stringResource(R.string.chat_tasks_now_needs_you)
        cut != null -> if (cut.plain) cut.reason.text() else stringResource(R.string.chat_tasks_now_cut, cut.reason)
        state == TaskState.Failed -> stringResource(R.string.chat_tasks_now_failed, todo.startError.orEmpty().trim())
        supervisorHandling -> stringResource(R.string.chat_tray_supervisor_handling)
        progress != null -> progress.text
        todo.agents.any { !it.startError.isNullOrBlank() } &&
            !todo.hasPriorAgentRound { key -> agents.firstOrNull { session -> session.key == key } } ->
            stringResource(R.string.chat_tasks_now_failed, todo.agents.first { !it.startError.isNullOrBlank() }.startError.orEmpty())
        prerequisiteWait != null -> prerequisiteWait.displayText()
        state == TaskState.NotStarted -> stringResource(R.string.chat_tasks_now_starting)
        else -> stringResource(R.string.chat_tasks_now_quiet)
    }
    JCard(onClick = { openTask(host, todo) }, status = if (state == TaskState.NeedsYou) Status.NeedsYou else null) {
        Column(verticalArrangement = Arrangement.spacedBy(Tokens.Space.s)) {
            Row(verticalAlignment = Alignment.CenterVertically, horizontalArrangement = Arrangement.spacedBy(Tokens.Space.s)) {
                TaskMark(state)
                Text(todo.title, Modifier.weight(1f), style = PersonaTheme.type.headline, color = PersonaTheme.palette.ink,
                    maxLines = 1, overflow = TextOverflow.Ellipsis)
                if (state != TaskState.Done && state != TaskState.Failed) since(todo.createdAt)?.let { Text(it, style = PersonaTheme.type.micro, color = PersonaTheme.palette.ink3) }
            }
            Text(todo.place(host, lead), style = PersonaTheme.type.caption, color = PersonaTheme.palette.ink2, maxLines = 1, overflow = TextOverflow.Ellipsis)
            val stepFor = (progress as? TaskNow.Step)?.takeIf { it.text == now }?.since?.let { since(it, clock) }
            // Its subagents add to its own progress, below it, and never stand in for it.
            val subagents = if (state == TaskState.Working || state == TaskState.NeedsYou) TaskNow.subagents(lead) else emptyList()
            Column(Modifier.fillMaxWidth().clip(PersonaTheme.shapes.controlShape).background(PersonaTheme.palette.sunken)
                .padding(horizontal = Tokens.Space.m, vertical = Tokens.Space.s), verticalArrangement = Arrangement.spacedBy(Tokens.Space.xxs)) {
                Text(if (stepFor != null) "$now · $stepFor" else now, style = PersonaTheme.type.callout, maxLines = 2,
                    overflow = TextOverflow.Ellipsis,
                    color = if (state == TaskState.NeedsYou || state == TaskState.Failed || cut != null) PersonaTheme.palette.status(Status.NeedsYou).text
                    else PersonaTheme.palette.ink)
                val names = subagents.take(3).joinToString(stringResource(R.string.chat_tasks_list_separator))
                if (subagents.isNotEmpty()) Text(if (subagents.size > 3) pluralStringResource(R.plurals.chat_tasks_subagents_many, subagents.size, names, subagents.size)
                    else stringResource(R.string.chat_tasks_subagents, names), style = PersonaTheme.type.caption,
                    color = PersonaTheme.palette.ink3, maxLines = 1, overflow = TextOverflow.Ellipsis)
                // Its running Workflows next to its subagents, the same line as the Agents list's (#2935).
                val workflow = if (state == TaskState.Working || state == TaskState.NeedsYou) WorkflowSummary.line(lead, clock) else null
                if (workflow != null) Row(verticalAlignment = Alignment.CenterVertically, horizontalArrangement = Arrangement.spacedBy(Tokens.Space.xs)) {
                    JIcon(WorkflowIcon, null, size = Tokens.Space.m, tint = PersonaTheme.palette.ai)
                    Text(workflow.text(), style = PersonaTheme.type.caption, color = PersonaTheme.palette.ink3, maxLines = 1, overflow = TextOverflow.Ellipsis)
                }
            }
            // what Persona sent its agent (#1542, #1623): the hand-off sent with this card is drawn only here
            TaskSentList(todo.id, host)
            if (state == TaskState.Done && todo.supervision != null) {
                Row(
                    verticalAlignment = Alignment.CenterVertically,
                    horizontalArrangement = Arrangement.spacedBy(Tokens.Space.xs),
                ) {
                    ReviewTag(todo)
                    AutoReviewRunningBadge(todo)
                }
            }
            if (state != TaskState.Done) Row(verticalAlignment = Alignment.CenterVertically, horizontalArrangement = Arrangement.spacedBy(Tokens.Space.s)) {
                // nobody works on it (#3618): said in the state's place, unless its agent waits for the user
                val orphaned = todo.orphanedLine.takeIf { state != TaskState.NeedsYou }
                if (orphaned != null) Text(orphaned.text(), Modifier.weight(1f, fill = false).testTag("task-orphaned-${todo.id}"), style = PersonaTheme.type.caption,
                    color = PersonaTheme.palette.cautionText, maxLines = 1, overflow = TextOverflow.Ellipsis)
                else if (prerequisiteWait == null) Text(state.label.text(), style = PersonaTheme.type.caption, color = PersonaTheme.palette.status(state.status()).text, maxLines = 1)
                ReviewTag(todo, Modifier.weight(1f, fill = false))
                AutoReviewRunningBadge(todo)
                Spacer(Modifier.weight(1f))
                if (state == TaskState.Failed) {
                    // Nothing to say a word to: the ways out are on the card — start it again as it was, or let it go.
                    JButton(stringResource(R.string.chat_tasks_retry), { host.tasks.retryTask(todo, host.onError) }, kind = JButtonKind.Quiet, size = JButtonSize.Small,
                        icon = PhIcons.ArrowClockwise, loading = TasksStore.retryKey(todo.id) in busy)
                    TaskRemoveButton(todo, host, icon = PhIcons.Trash)
                } else {
                    // The model service cut its turn off: "Continue" tells its agent to go on, as the chat's "Retry" does (#1516).
                    if (cut?.canContinue == true) JButton(stringResource(R.string.chat_tasks_continue), { host.tasks.retryTask(todo, host.onError) }, kind = JButtonKind.Quiet,
                        size = JButtonSize.Small, icon = PhIcons.ArrowClockwise, loading = TasksStore.retryKey(todo.id) in busy)
                    JButton(stringResource(R.string.chat_tasks_say), { host.tasks.setRoute(host.conversation, todo.id) }, kind = JButtonKind.Quiet, size = JButtonSize.Small,
                        icon = PhIcons.PaperPlaneTilt)
                }
            }
        }
    }
}

/** A task of another day, folded into a line. */
@Composable
private fun TaskLine(todo: Todo, host: AssistantTaskHost) {
    val state = host.tasks.stateOf(todo, host.sessions)
    Row(Modifier.fillMaxWidth().clip(PersonaTheme.shapes.controlShape).background(PersonaTheme.palette.sunken)
        .clickable { openTask(host, todo) }.padding(horizontal = Tokens.Space.m, vertical = Tokens.Space.s),
        verticalAlignment = Alignment.CenterVertically, horizontalArrangement = Arrangement.spacedBy(Tokens.Space.s)) {
        TaskMark(state)
        Text(todo.title, Modifier.weight(1f), style = PersonaTheme.type.callout, color = PersonaTheme.palette.ink, maxLines = 1, overflow = TextOverflow.Ellipsis)
        Text(state.label.text(), style = PersonaTheme.type.caption, color = PersonaTheme.palette.status(state.status()).text, maxLines = 1)
    }
}

@Composable
private fun ReceiptCard(item: FeedItem, host: AssistantTaskHost, todos: List<Todo>) {
    when (val look = InterruptLook.of(item)) { // what the hub worked out of an interrupted receipt (#3834)
        InterruptLook.Hidden -> return
        is InterruptLook.Batch -> return InterruptBatchCard(look.batch, host, todos)
        is InterruptLook.Resolved -> return InterruptHandledLine(item, look.resolution, host, todos)
        InterruptLook.Pending, null -> Unit
    }
    val outcome = receiptState(item)
    if (outcome == "interrupted") return InterruptedReceipt(item, host, todos)
    val failed = outcome == "failed"
    val todo = todos.firstOrNull { it.id == item.ref }
    val title = receiptTitle(item, todo) ?: stringResource(R.string.chat_tasks_default_title)
    // A failed start's banner follows its task: "Retry" while it is still failed (with its latest error), a quiet line once
    // it was started again, so no stale error stays in the conversation (#1396).
    val state = todo?.let { host.tasks.stateOf(it, host.sessions) }
    if (failed && todo != null && state != TaskState.Failed) {
        Row(Modifier.clip(PersonaTheme.shapes.controlShape).clickable { openTask(host, todo) }.padding(vertical = Tokens.Space.xs),
            verticalAlignment = Alignment.CenterVertically, horizontalArrangement = Arrangement.spacedBy(Tokens.Space.xs)) {
            JIcon(if (state == TaskState.NotStarted) PhIcons.ArrowClockwise else PhIcons.Check, decorative = true, size = Tokens.Space.m,
                tint = PersonaTheme.palette.ink2)
            Text(stringResource(if (state == TaskState.NotStarted) R.string.chat_tasks_restarting else R.string.chat_tasks_restarted, title), style = PersonaTheme.type.caption,
                color = PersonaTheme.palette.ink2, maxLines = 1, overflow = TextOverflow.Ellipsis)
        }
        return
    }
    val busy by host.tasks.busy.collectAsStateWithLifecycle()
    // A done receipt ends a stretch of work, not the task: while its todo is open (the agent stopped unfinished, waits on
    // the user…) it says so, not "done"; done once the todo is done or its agent has an unread completion (#6153).
    val stopped = !failed && todo != null &&
        todo.effectiveDoneAt { key -> host.sessions.firstOrNull { session -> session.key == key } } == null &&
        state != TaskState.Unread
    val tone = if (failed) PersonaTheme.palette.danger else if (stopped) PersonaTheme.palette.idle else PersonaTheme.palette.done
    val summary = todo?.startError?.takeIf { failed && it.isNotBlank() }?.let { stringResource(R.string.chat_tasks_now_failed, it.trim()) } ?: item.field("summary")
    Row(Modifier.fillMaxWidth().clip(PersonaTheme.shapes.cardShape).background(PersonaTheme.palette.statusSurface).padding(Tokens.Space.l),
        horizontalArrangement = Arrangement.spacedBy(Tokens.Space.m)) {
        JIcon(if (failed) PhIcons.WarningCircle else if (stopped) PhIcons.Clock else PhIcons.CheckCircle, decorative = true, tint = tone.dot)
        Column(Modifier.weight(1f), verticalArrangement = Arrangement.spacedBy(Tokens.Space.xs)) {
            Text(stringResource(if (failed) R.string.chat_tasks_receipt_failed_title else if (stopped) R.string.chat_tasks_receipt_stopped_title
                else R.string.chat_tasks_receipt_done_title, title), style = PersonaTheme.type.headline, color = PersonaTheme.palette.ink)
            summary?.let { if (failed) Text(it, style = PersonaTheme.type.callout, color = PersonaTheme.palette.ink2, maxLines = 4, overflow = TextOverflow.Ellipsis)
                else ReceiptSummary(it) }
            if (failed && todo != null) JButton(stringResource(R.string.chat_tasks_retry), { host.tasks.retryTask(todo, host.onError) }, kind = JButtonKind.Secondary,
                size = JButtonSize.Small, icon = PhIcons.ArrowClockwise, loading = TasksStore.retryKey(todo.id) in busy)
            // its pull request and the task, as iOS's receipt offers them
            val pr = item.field("pr")?.let { url -> trayPullRequestNumber(url)?.let { url to it } }
            if (pr != null) Row(horizontalArrangement = Arrangement.spacedBy(Tokens.Space.s)) {
                val uri = androidx.compose.ui.platform.LocalUriHandler.current
                JButton(stringResource(R.string.chat_tray_pr_number, pr.second), { uri.openUri(pr.first) }, Modifier.testTag("receipt-pr"),
                    kind = JButtonKind.Secondary, size = JButtonSize.Small, icon = persona.core.designsystem.icons.PersonaIcons.pullRequest)
                if (!failed && todo != null) TaskReceiptLook(todo, host)
            } else if (!failed && todo != null) TaskReceiptLook(todo, host)
        }
    }
}

/** What the task's agent said last, its Markdown styled and its web links linked, in four lines (#1508). */
@Composable
private fun ReceiptSummary(md: String) {
    Text(summaryWords(md), style = PersonaTheme.type.callout, color = PersonaTheme.palette.ink2, maxLines = 4, overflow = TextOverflow.Ellipsis)
}

internal enum class InterruptedReceiptMode { Open, Resumed, Finished }

internal fun FeedItem.receiptSessionKey(): SessionKey? {
    val machineId = field("machine_id")?.trim().orEmpty()
    val sessionId = field("session_id")?.trim().orEmpty()
    return if (machineId.isNotEmpty() && sessionId.isNotEmpty()) SessionKey(machineId, sessionId) else null
}

private fun Session.enteredStateAfter(receiptAt: Instant?): Boolean {
    if (receiptAt == null) return true
    return parseTime(stateSince)?.isAfter(receiptAt) == true
}

internal fun interruptedReceiptCut(
    item: FeedItem,
    agents: List<Session>,
    loadedByKey: Map<SessionKey, Session>,
    lead: Session?,
): Interruption? {
    val receiptKey = item.receiptSessionKey()
    if (receiptKey != null) {
        // Prefer the exact session named by the receipt (#10465); never borrow an unrelated session's error or
        // non-continuable status when this receipt's session is recoverable or not yet loaded locally.
        return loadedByKey[receiptKey]?.let { Interruption.of(it) }
    }
    return Interruption.of(lead) ?: agents.firstNotNullOfOrNull { Interruption.of(it) }
}

internal fun interruptedReceiptMode(
    item: FeedItem,
    todo: Todo?,
    state: TaskState?,
    stillInterrupted: Boolean,
    agents: List<Session> = emptyList(),
    loadedByKey: Map<SessionKey, Session> = emptyMap(),
    pendingCards: Map<SessionKey, List<Interaction>> = emptyMap(),
): InterruptedReceiptMode {
    if (todo == null) return InterruptedReceiptMode.Open
    if (state == TaskState.Done) return InterruptedReceiptMode.Finished

    val resolutionPending = item.field("resolution") == "pending"
    val silent = item.field("cause") in silentCauses
    val receiptKey = item.receiptSessionKey()
    val receiptAt = parseTime(item.at)
    val matchedLoaded = receiptKey?.let { loadedByKey[it] }

    val newLinkedAfterReceipt = receiptAt != null && todo.activeAgents.any { a ->
        a.dismissedAt == null && a.key != receiptKey && parseTime(a.linkedAt)?.isAfter(receiptAt) == true
    }

    fun isWorking(session: Session): Boolean =
        todoAgentState(session.key, session, pendingCards) == AgentState.Working

    // Match server interruptions.go:298: only work that entered Working strictly after receiptAt (never a pre-existing
    // Working turn whose updatedAt merely ticked) or a newly linked agent counts as resumption.
    val matchedWorking = matchedLoaded != null && isWorking(matchedLoaded) && matchedLoaded.enteredStateAfter(receiptAt)
    val otherWorkingAfterReceipt = receiptAt != null && agents.any { session ->
        session.key != receiptKey &&
            loadedByKey[session.key] != null &&
            isWorking(session) &&
            session.enteredStateAfter(receiptAt)
    }

    if (matchedWorking || otherWorkingAfterReceipt || newLinkedAfterReceipt) {
        return InterruptedReceiptMode.Resumed
    }

    // When the receipt names a specific session (#10465), judge its interruption state directly rather than letting
    // pre-existing work on another session or unloaded session details collapse it to Resumed.
    if (receiptKey != null) {
        if (matchedLoaded == null) {
            return if (resolutionPending || stillInterrupted) InterruptedReceiptMode.Open else InterruptedReceiptMode.Resumed
        }
        if (matchedLoaded.interrupted && todo.supervision?.state != "parked") {
            return InterruptedReceiptMode.Open
        }
        if (resolutionPending) {
            // A turn with no output the hub still has pending (#10187): stays open until resolved or worked/finished.
            if (silent) return InterruptedReceiptMode.Open
            // A pending non-silent interruption stays open unless the session transitioned to a new non-interrupted
            // state strictly after the receipt (a bare updatedAt refresh with stateSince <= receiptAt is not recovery).
            if (receiptAt == null || !matchedLoaded.enteredStateAfter(receiptAt)) {
                return InterruptedReceiptMode.Open
            }
        }
        return InterruptedReceiptMode.Resumed
    }

    // Legacy receipts without machine_id/session_id:
    if (stillInterrupted) return InterruptedReceiptMode.Open
    if (resolutionPending) {
        val anyLoaded = agents.any { loadedByKey[it.key] != null }
        if (!anyLoaded) return InterruptedReceiptMode.Open
        if (silent) {
            val anyWorking = agents.any {
                loadedByKey[it.key] != null && isWorking(it) && it.enteredStateAfter(receiptAt)
            }
            if (!anyWorking && (receiptAt != null || state != TaskState.Working)) return InterruptedReceiptMode.Open
        } else if (receiptAt != null) {
            val anyTransitioned = agents.any { session ->
                val loaded = loadedByKey[session.key] ?: return@any false
                !loaded.interrupted && loaded.enteredStateAfter(receiptAt)
            }
            if (!anyTransitioned) return InterruptedReceiptMode.Open
        }
    }
    return InterruptedReceiptMode.Resumed
}

/** A task the model service cut off (#1516): red, why in words, "Continue" while it is still cut off; once its agent went on,
 *  a quiet line that opens the task (a later receipt says how it ended). */
@Composable
private fun InterruptedReceipt(item: FeedItem, host: AssistantTaskHost, todos: List<Todo>) {
    val todo = todos.firstOrNull { it.id == item.ref }
    val title = receiptTitle(item, todo) ?: stringResource(R.string.chat_tasks_default_title)
    val pendingCards = remember(host.pending) { indexPendingCards(host.pending) }
    val loadedByKey = host.tasks.loadedSessionsByKey(host.sessions)
    val agents = todo?.let { host.tasks.agentsOf(it, loadedByKey) }.orEmpty()
    val state = todo?.let { host.tasks.stateOfAgents(it, agents, host.pending) }
    val stillInterrupted = todo != null && host.tasks.isInterruptedAgents(todo, agents, host.pending)
    when (val mode = interruptedReceiptMode(item, todo, state, stillInterrupted, agents, loadedByKey, pendingCards)) {
        InterruptedReceiptMode.Finished, InterruptedReceiptMode.Resumed -> {
            if (todo != null) {
                val finished = mode == InterruptedReceiptMode.Finished
                Row(Modifier.clip(PersonaTheme.shapes.controlShape).clickable { openTask(host, todo) }.padding(vertical = Tokens.Space.xs),
                    verticalAlignment = Alignment.CenterVertically, horizontalArrangement = Arrangement.spacedBy(Tokens.Space.xs)) {
                    JIcon(if (finished) PhIcons.Check else PhIcons.ArrowClockwise, decorative = true, size = Tokens.Space.m,
                        tint = PersonaTheme.palette.ink2)
                    Text(stringResource(if (finished) R.string.chat_tasks_finished_line else R.string.chat_tasks_resumed_line, title), style = PersonaTheme.type.caption, color = PersonaTheme.palette.ink2, maxLines = 1,
                        overflow = TextOverflow.Ellipsis)
                }
                return
            }
        }
        InterruptedReceiptMode.Open -> Unit
    }
    val busy by host.tasks.busy.collectAsStateWithLifecycle()
    val lead = todo?.let { host.tasks.leadOfAgents(agents, host.pending) }
    val cut = todo?.let { interruptedReceiptCut(item, agents, loadedByKey, lead) }
    val reason = cut?.reason ?: ApiErrorInfo.parse(item.field("error") ?: item.field("summary"))?.reason
    // A turn with no output (#10187): the hub's own sentence, from the lead's row, or the receipt's (its cause says so)
    // when the row is not at hand: never "Model service error".
    val plain = cut?.takeIf { it.plain }?.reason?.text() ?: item.field("error")?.takeIf { item.field("cause") in silentCauses }
    val tone = PersonaTheme.palette.danger
    Row(Modifier.fillMaxWidth().clip(PersonaTheme.shapes.cardShape).background(PersonaTheme.palette.statusSurface).padding(Tokens.Space.l),
        horizontalArrangement = Arrangement.spacedBy(Tokens.Space.m)) {
        JIcon(PhIcons.WarningCircle, decorative = true, tint = tone.dot)
        Column(Modifier.weight(1f), verticalArrangement = Arrangement.spacedBy(Tokens.Space.xs)) {
            Text(stringResource(R.string.chat_tasks_interrupted_title, title), style = PersonaTheme.type.headline, color = PersonaTheme.palette.ink)
            Text(plain ?: if (reason != null) stringResource(R.string.chat_tasks_now_cut, reason) else stringResource(R.string.chat_tasks_now_cut_plain), style = PersonaTheme.type.callout,
                color = PersonaTheme.palette.ink2, maxLines = 4, overflow = TextOverflow.Ellipsis)
            Row(horizontalArrangement = Arrangement.spacedBy(Tokens.Space.s)) {
                if (todo != null && cut?.canContinue != false) JButton(stringResource(R.string.chat_tasks_continue), { host.tasks.retryTask(todo, host.onError) },
                    kind = JButtonKind.Secondary, size = JButtonSize.Small, icon = PhIcons.ArrowClockwise,
                    loading = TasksStore.retryKey(todo.id) in busy)
                if (todo != null) TaskReceiptLook(todo, host)
            }
        }
    }
}

@Composable
private fun resolutionLabel(r: InterruptResolution): String = stringResource(when (r) {
    InterruptResolution.Pending -> R.string.chat_tasks_interrupt_pending
    InterruptResolution.Cancelled -> R.string.chat_tasks_interrupt_cancelled
    InterruptResolution.Rerouted -> R.string.chat_tasks_interrupt_rerouted
    InterruptResolution.Resumed -> R.string.chat_tasks_interrupt_resumed
    InterruptResolution.Accepted -> R.string.chat_tasks_interrupt_accepted
    InterruptResolution.Done -> R.string.chat_tasks_interrupt_done
})

/** The receipt causes of a turn with no output (#10187), whose `error` is the hub's own sentence for it. */
private val silentCauses = setOf("no_output", "stopped")

/** What cut a batch off (the hub's `cause`); one this build doesn't know reads as a model service error. */
@Composable
private fun causeLabel(cause: String): String = stringResource(when (cause) {
    "rate_limited" -> R.string.chat_tasks_interrupt_cause_rate_limited
    "auth" -> R.string.chat_tasks_interrupt_cause_auth
    "model_route" -> R.string.chat_tasks_interrupt_cause_model_route
    "no_output" -> R.string.chat_tasks_interrupt_cause_no_output
    "stopped" -> R.string.chat_tasks_interrupt_cause_stopped
    else -> R.string.chat_tasks_interrupt_cause_model_error
})

/** An interrupted task that was dealt with since (#3834): a grey line with its result; it opens the task. */
@Composable
private fun InterruptHandledLine(item: FeedItem, resolution: InterruptResolution, host: AssistantTaskHost, todos: List<Todo>) {
    val todo = todos.firstOrNull { it.id == item.ref }
    val title = receiptTitle(item, todo) ?: stringResource(R.string.chat_tasks_default_title)
    Row(Modifier.clip(PersonaTheme.shapes.controlShape).let { if (todo != null) it.clickable { openTask(host, todo) } else it }
        .padding(vertical = Tokens.Space.xs),
        verticalAlignment = Alignment.CenterVertically, horizontalArrangement = Arrangement.spacedBy(Tokens.Space.xs)) {
        JIcon(PhIcons.Info, decorative = true, size = Tokens.Space.m, tint = PersonaTheme.palette.ink2)
        Text(stringResource(R.string.chat_tasks_interrupt_handled, title, resolutionLabel(resolution)), style = PersonaTheme.type.caption,
            color = PersonaTheme.palette.ink2, maxLines = 1, overflow = TextOverflow.Ellipsis)
    }
}

/** Several tasks one outage cut off (#3834): one card, its cause and how many are handled and still pending; it opens
 *  to each task and its result. Red only while one is pending. */
@Composable
private fun InterruptBatchCard(batch: InterruptBatch, host: AssistantTaskHost, todos: List<Todo>) {
    var open by rememberSaveable(batch.tasks.firstOrNull()?.receipt) { mutableStateOf(false) }
    val palette = PersonaTheme.palette
    val pending = batch.pending > 0
    val cause = causeLabel(batch.cause)
    val title = batch.machine?.let { pluralStringResource(R.plurals.chat_tasks_interrupt_batch_on, batch.total, cause, it, batch.total) }
        ?: pluralStringResource(R.plurals.chat_tasks_interrupt_batch, batch.total, cause, batch.total)
    val counts = if (pending) stringResource(R.string.chat_tasks_interrupt_counts, batch.resolved, batch.pending)
        else stringResource(R.string.chat_tasks_interrupt_all_handled)
    Column(Modifier.fillMaxWidth().clip(PersonaTheme.shapes.cardShape).background(if (pending) palette.statusSurface else palette.sunken)) {
        Row(Modifier.fillMaxWidth().clickable { open = !open }.padding(Tokens.Space.l), horizontalArrangement = Arrangement.spacedBy(Tokens.Space.m)) {
            JIcon(PhIcons.WarningCircle, decorative = true, tint = if (pending) palette.danger.dot else palette.ink3)
            Column(Modifier.weight(1f), verticalArrangement = Arrangement.spacedBy(Tokens.Space.xs)) {
                Text(title, style = PersonaTheme.type.headline, color = if (pending) palette.ink else palette.ink2)
                Text(counts, style = PersonaTheme.type.callout, color = palette.ink2)
            }
            JIcon(if (open) PhIcons.CaretDown else PhIcons.CaretRight, decorative = true, size = Tokens.Space.m, tint = palette.ink3)
        }
        if (open) Column(Modifier.fillMaxWidth().padding(start = Tokens.Space.l, end = Tokens.Space.l, bottom = Tokens.Space.m),
            verticalArrangement = Arrangement.spacedBy(Tokens.Space.xs)) {
            batch.tasks.forEach { task ->
                val todo = todos.firstOrNull { it.id == task.todoId }
                Row(Modifier.fillMaxWidth().clip(PersonaTheme.shapes.controlShape).let { if (todo != null) it.clickable { openTask(host, todo) } else it }
                    .padding(vertical = Tokens.Space.xs), verticalAlignment = Alignment.CenterVertically,
                    horizontalArrangement = Arrangement.spacedBy(Tokens.Space.s)) {
                    Text(todo?.title ?: task.title, Modifier.weight(1f), style = PersonaTheme.type.callout, color = palette.ink, maxLines = 1,
                        overflow = TextOverflow.Ellipsis)
                    Text(resolutionLabel(task.resolution), style = PersonaTheme.type.callout, maxLines = 1,
                        color = if (task.resolution == InterruptResolution.Pending) palette.danger.text else palette.ink2)
                }
            }
        }
    }
}

/**
 * What the assistant added on the phone, with Undo as on iOS `QuickResultCard`: the event comes off the phone and the
 * card reads Undone, dimmed; Android has no reminders store, so reminder cards keep none (`TasksStore.canUndoQuickResult`).
 */
@Composable
private fun QuickResultLine(result: QuickResult, host: AssistantTaskHost) {
    val undos by host.tasks.quickResultUndos.collectAsStateWithLifecycle()
    val state = result.itemId?.let { undos[it] } ?: QuickResultUndo.Added
    val feedback = persona.core.designsystem.LocalAppFeedback.current
    val failed = stringResource(R.string.chat_tasks_quick_undo_failed)
    val haptics = persona.core.designsystem.rememberHaptics()
    val scope = rememberCoroutineScope()
    QuickResultCard(result, state, onUndo = if (host.tasks.canUndoQuickResult(result)) ({
        haptics(persona.core.designsystem.Haptic.Tap)
        scope.launch {
            // Success buzzes as iOS's `Haptics.success()`; a failure is the chat's error toast.
            if (host.tasks.undoQuickResult(result)) haptics(persona.core.designsystem.Haptic.Success)
            else feedback?.notice(failed, persona.core.designsystem.FeedbackStyle.Error)
        }
    }) else null)
}

/** The card itself; the chat passes its Undo state and what a tap on Undo does. */
@Composable
internal fun QuickResultCard(result: QuickResult, undoState: QuickResultUndo = QuickResultUndo.Added, onUndo: (() -> Unit)? = null) {
    val locale = currentLocale
    val time = AssistantLines.time(result.time)?.let { LocalizedFormats.format(it, LocalizedFormats.MONTH_DAY_TIME, locale) }
    val undone = undoState == QuickResultUndo.Undone
    val source = result.sourceDeviceName?.trim()?.takeIf { it.isNotEmpty() } ?: when (result.sourceDevicePlatform?.trim()?.lowercase()) {
        "android" -> "Android"
        "ios", "ios-app", "iphone" -> "iPhone"
        else -> null
    }
    // Undone gives way, as the same card does on iOS.
    val alpha by animateFloatAsState(if (undone) QuickResultUndoneAlpha else 1f,
        if (PersonaTheme.reduceMotion) snap() else tween(PersonaTheme.motion.standard), label = "quick-result-undone")
    Row(Modifier.fillMaxWidth().clip(PersonaTheme.shapes.cardShape).background(PersonaTheme.palette.sunken).padding(Tokens.Space.m)
        .stableAlpha(alpha),
        verticalAlignment = Alignment.CenterVertically, horizontalArrangement = Arrangement.spacedBy(Tokens.Space.m)) {
        JIcon(if (result.reminder) PhIcons.BellSimple else PhIcons.CalendarCheck, decorative = true,
            tint = if (result.reminder) PersonaTheme.palette.caution else PersonaTheme.palette.accent)
        Column(Modifier.weight(1f)) {
            Text(stringResource(when {
                undone -> R.string.chat_tasks_quick_undone
                result.reminder -> R.string.chat_tasks_quick_reminder
                else -> R.string.chat_tasks_quick_calendar
            }), style = PersonaTheme.type.bodyStrong, color = PersonaTheme.palette.ink)
            Text(listOfNotNull(time, result.title, result.place).joinToString(" · "), style = PersonaTheme.type.caption,
                color = PersonaTheme.palette.ink2, maxLines = 1, overflow = TextOverflow.Ellipsis)
            if (source != null) {
                Text(stringResource(R.string.chat_content_from, source), style = PersonaTheme.type.caption,
                    color = PersonaTheme.palette.ink2, maxLines = 1, overflow = TextOverflow.Ellipsis)
            }
        }
        if (!undone && onUndo != null) JButton(stringResource(R.string.chat_tasks_quick_undo), onUndo,
            kind = JButtonKind.Secondary, size = JButtonSize.Small, enabled = undoState != QuickResultUndo.Undoing)
    }
}

/** How far an undone quick result gives way (iOS's 0.6 on the same card). */
private const val QuickResultUndoneAlpha = 0.6f

// ── Today ──

private fun JsonObject.list(name: String): List<JsonObject> = (this[name] as? JsonArray)?.mapNotNull { it as? JsonObject }.orEmpty()
private fun JsonObject.str(name: String): String? = (this[name] as? JsonPrimitive)?.takeIf { it.isString }?.contentOrNull

@Composable
private fun TodayCard(item: FeedItem, host: AssistantTaskHost, todos: List<Todo>) {
    val body = item.body as? JsonObject ?: return
    data class TodayRow(val icon: PhIcon, val status: Status?, val title: String, val detail: String?, val action: String?,
        val detailLines: Int = 2, val run: (() -> Unit)?)
    val locale = currentLocale
    val separator = stringResource(R.string.chat_tasks_list_separator)
    val rows = buildList {
        val done = body.list("done")
        if (done.isNotEmpty()) add(TodayRow(PhIcons.CheckCircle, Status.Unread,
            if (done.size == 1) stringResource(R.string.chat_today_done_one, done[0].str("title").orEmpty())
            else pluralStringResource(R.plurals.chat_today_done_many, done.size, done.size),
            done.takeIf { it.size > 1 }?.joinToString(separator) { it.str("title").orEmpty() }, stringResource(R.string.chat_tasks_look),
            run = todos.firstOrNull { it.id == done[0].str("id") }?.let { t -> { openTask(host, t) } }))
        val waiting = body.list("waiting")
        if (waiting.isNotEmpty()) {
            // what each waits on, under the title (#4752, as the web's #4478): one line per task, the count of the rest after them
            val asks = todayWaiting(waiting.map { it.str("id").orEmpty() to it.str("title").orEmpty() }, todos, { host.tasks.lead(it, host.sessions) }, host.cards)
            val labelValue = stringResource(R.string.chat_label_value)
            val lines = asks.lines.map { line ->
                val ask = line.ask
                when {
                    waiting.size == 1 -> ask?.text().orEmpty()
                    ask != null -> labelValue.format(line.title, ask.text())
                    else -> line.title
                }
            } + listOfNotNull(asks.more.takeIf { it > 0 }?.let { pluralStringResource(R.plurals.chat_today_more_waiting, it, it) })
            add(TodayRow(PhIcons.Hand, Status.NeedsYou,
                if (waiting.size == 1) stringResource(R.string.chat_today_waiting_one, waiting[0].str("title").orEmpty())
                else pluralStringResource(R.plurals.chat_today_waiting_many, waiting.size, waiting.size),
                lines.takeIf { it.isNotEmpty() }?.joinToString("\n"), stringResource(R.string.chat_today_go),
                detailLines = lines.size.coerceAtLeast(2), run = todos.firstOrNull { it.id == waiting[0].str("id") }?.let { t -> { openTask(host, t) } }))
        }
        item.number("working")?.takeIf { it > 0 }?.let {
            add(TodayRow(PhIcons.GearSix, Status.Working, pluralStringResource(R.plurals.chat_today_working, it.toInt(), it.toInt()), null, null, run = null))
        }
        body.list("meetings").take(3).forEach { m ->
            val t = AssistantLines.time(m.str("start"))?.let { LocalizedFormats.format(it, LocalizedFormats.TIME, locale) }.orEmpty()
            val name = m.str("title").orEmpty()
            val prompt = stringResource(R.string.chat_today_prepare_prompt, t, name)
            add(TodayRow(PhIcons.CalendarBlank, null, "$t $name", null, stringResource(R.string.chat_today_prepare)) { host.say(prompt) })
        }
        val atMe = body.list("at_me")
        if (atMe.isNotEmpty()) {
            val mentions = pluralStringResource(R.plurals.chat_today_at_me, atMe.size, atMe.size)
            val unread = item.number("unread")?.takeIf { it > 0 }
            val preview = stringResource(R.string.chat_label_value)
            val prompt = stringResource(R.string.chat_today_review_prompt)
            add(TodayRow(PhIcons.At, null,
                if (unread != null) stringResource(R.string.chat_today_at_me_unread, mentions, unread.toInt()) else mentions,
                atMe.take(2).joinToString("\n") { c -> c.str("preview")?.let { preview.format(c.str("name").orEmpty(), it) } ?: c.str("name").orEmpty() },
                stringResource(R.string.chat_today_review)) { host.say(prompt) })
        }
    }
    JCard {
        Text(stringResource(R.string.chat_today_title), style = PersonaTheme.type.caption, color = PersonaTheme.palette.ink2)
        if (rows.isEmpty()) Text(stringResource(R.string.chat_today_empty), style = PersonaTheme.type.callout, color = PersonaTheme.palette.ink2)
        rows.forEachIndexed { n, r ->
            if (n > 0) HorizontalDivider(color = PersonaTheme.palette.line)
            Row(Modifier.padding(vertical = Tokens.Space.s), verticalAlignment = Alignment.CenterVertically,
                horizontalArrangement = Arrangement.spacedBy(Tokens.Space.m)) {
                JIcon(r.icon, decorative = true, tint = r.status?.let { PersonaTheme.palette.status(it).text } ?: PersonaTheme.palette.accent)
                Column(Modifier.weight(1f)) {
                    Text(r.title, style = PersonaTheme.type.callout, color = PersonaTheme.palette.ink, maxLines = 2, overflow = TextOverflow.Ellipsis)
                    r.detail?.let { Text(it, style = PersonaTheme.type.caption, color = PersonaTheme.palette.ink2, maxLines = r.detailLines, overflow = TextOverflow.Ellipsis) }
                }
                if (r.action != null && r.run != null) JButton(r.action, r.run, kind = JButtonKind.Secondary, size = JButtonSize.Small)
            }
        }
    }
}

// ── message cards ──

@Composable
internal fun MessageCard(item: FeedItem, host: AssistantTaskHost, todos: List<Todo>, enabled: Boolean = true) {
    if (item.ref == null) return
    val feedback = persona.core.designsystem.LocalAppFeedback.current
    val resources = androidx.compose.ui.platform.LocalContext.current.resources
    val busy by host.tasks.busy.collectAsStateWithLifecycle()
    var draft by remember(item.id) { mutableStateOf(item.field("draft").orEmpty()) }
    val blank = if (!item.canSend) null else draftPlaceholder(draft)
    val todo = todos.firstOrNull { it.id == item.field("todo_id") }
    val send = persona.core.designsystem.JAction(stringResource(R.string.chat_tasks_send),
        onClick = { host.tasks.sendMessage(item, draft, host.onError) }, enabled = enabled && blank == null && draft.isNotBlank())
    val later = persona.core.designsystem.JAction(stringResource(R.string.chat_tasks_later), onClick = { host.tasks.putOff(item.id) }, enabled = enabled)
    val dismiss = persona.core.designsystem.JAction(stringResource(R.string.chat_tasks_dismiss_draft), onClick = {
        host.tasks.dismissMessage(item, host.onError) { dismissal ->
            feedback?.notice(resources.getString(R.string.chat_tasks_draft_dismissed),
                persona.core.designsystem.FeedbackAction(resources.getString(R.string.chat_tasks_undo_draft)) {
                    host.tasks.undoDismissMessage(dismissal, host.onError)
                })
        }
    }, enabled = enabled)
    // Every style shares the read-only -> Edit -> Done draft flow so outgoing replies stay protected from accidental edits.
    GlassMessageCard(item, host, todo, draft, { draft = it }, blank, item.id in busy, send, later, dismiss)
}

/** The task a message is about, live, in a well; a tap opens it. */
@Composable
private fun MessageTaskRow(todo: Todo, host: AssistantTaskHost) {
    val state = host.tasks.stateOf(todo, host.sessions)
    Row(Modifier.fillMaxWidth().clip(PersonaTheme.shapes.controlShape).background(PersonaTheme.palette.sunken)
        .clickable { openTask(host, todo) }.padding(horizontal = Tokens.Space.m, vertical = Tokens.Space.s),
        verticalAlignment = Alignment.CenterVertically, horizontalArrangement = Arrangement.spacedBy(Tokens.Space.s)) {
        TaskMark(state)
        Text(todo.title, style = PersonaTheme.type.callout, color = PersonaTheme.palette.ink, maxLines = 1)
        val lead = host.tasks.lead(todo, host.sessions)
        Text(TaskNow.of(lead, lead?.agentState == AgentState.Working)?.text ?: state.label.text(), Modifier.weight(1f), style = PersonaTheme.type.caption,
            color = PersonaTheme.palette.ink2, maxLines = 1, overflow = TextOverflow.Ellipsis)
    }
}

/**
 * A message card on Glass, as iOS's `MessageCard`: who wrote where (a mail or group chat mark), the message behind a quote
 * bar, the task it is about, and the reply drafted from the task's progress, read until Edit opens it for typing; Send and
 * Edit, then Later and Don't handle. A sent, filed or dismissed card keeps its reply as text, with what became of it.
 */
@Composable
private fun GlassMessageCard(item: FeedItem, host: AssistantTaskHost, todo: Todo?, draft: String, onDraft: (String) -> Unit,
    blank: String?, busy: Boolean, send: persona.core.designsystem.JAction, later: persona.core.designsystem.JAction,
    dismiss: persona.core.designsystem.JAction) {
    val palette = PersonaTheme.palette
    val type = PersonaTheme.type
    var editing by remember(item.id) { mutableStateOf(false) }
    // iOS `Theme.loop`: a message from outside, on its mark and its quote bar
    val loop = if (palette.dark) Tokens.Common.Dark.loop else Tokens.Common.Light.loop
    val sent = item.sent
    val filed = item.filedAt != null
    val dismissed = item.dismissedAt != null
    val open = sent == null && !filed && !dismissed && item.canSend
    val (heading, icon, tint) = when {
        sent != null -> Triple(R.string.chat_tasks_message_replied, persona.core.designsystem.icons.PersonaIcons.done, palette.done.text)
        dismissed -> Triple(R.string.chat_tasks_draft_dismissed, persona.core.designsystem.icons.PersonaIcons.handledElsewhere, palette.ink2)
        filed -> Triple(R.string.chat_tasks_message_filed_title, persona.core.designsystem.icons.PersonaIcons.handledElsewhere, palette.ink2)
        else -> Triple(R.string.chat_tasks_message_drafted, persona.core.designsystem.icons.PersonaIcons.draftReply, palette.accent)
    }
    JCard(Modifier.testTag("message-card-${item.id}"), padding = Tokens.Space.l) {
        Column(verticalArrangement = Arrangement.spacedBy(Tokens.Space.s)) {
            Row(verticalAlignment = Alignment.CenterVertically, horizontalArrangement = Arrangement.spacedBy(Tokens.Space.s)) {
                JIcon(if (item.field("source") == "mail") persona.core.designsystem.icons.PersonaIcons.mail
                    else persona.core.designsystem.icons.PersonaIcons.groupChat, decorative = true, size = Tokens.Space.m,
                    tint = loop)
                Text(listOfNotNull(item.field("sender"), item.field("chat")).filter(String::isNotEmpty).joinToString(" · "),
                    style = type.caption, color = palette.ink2, maxLines = 1, overflow = TextOverflow.Ellipsis)
            }
            Row(Modifier.height(androidx.compose.foundation.layout.IntrinsicSize.Min)) {
                androidx.compose.foundation.layout.Box(Modifier.width(persona.core.designsystem.RichTextTokens.quoteBar).fillMaxHeight()
                    .clip(CircleShape).background(loop))
                Text(item.field("text").orEmpty(), Modifier.padding(start = Tokens.Space.m), style = type.body, color = palette.ink,
                    maxLines = 4, overflow = TextOverflow.Ellipsis)
            }
            if (todo != null) MessageTaskRow(todo, host)
            Column(Modifier.fillMaxWidth().clip(PersonaTheme.shapes.controlShape)
                .background(if (filed || dismissed) palette.sunken else palette.statusSurface)
                .padding(Tokens.Space.m), verticalArrangement = Arrangement.spacedBy(Tokens.Space.xs)) {
                Row(verticalAlignment = Alignment.CenterVertically, horizontalArrangement = Arrangement.spacedBy(Tokens.Space.xs)) {
                    JIcon(icon, decorative = true, size = Tokens.Space.m, tint = tint)
                    Text(stringResource(heading), style = type.caption, color = tint, maxLines = 1, overflow = TextOverflow.Ellipsis)
                }
                // Sent: what the hub says went out, which may have been edited on another device.
                // Dismissed/filed: keep the hub's draft text rather than any unsaved local edit.
                if (editing && open) BasicTextField(draft, onDraft, Modifier.fillMaxWidth().testTag("message-card-field"),
                    textStyle = type.body.copy(color = palette.ink), cursorBrush = SolidColor(palette.accent))
                else {
                    val displayed = sent?.text ?: if (filed || dismissed) item.field("draft").orEmpty() else draft.ifEmpty { item.field("draft").orEmpty() }
                    if (displayed.isNotEmpty()) Text(displayed, style = type.body,
                        color = if (filed || dismissed) palette.ink2 else palette.ink)
                }
            }
            if (blank != null) Text(stringResource(R.string.chat_tasks_message_blank, blank), style = type.caption, color = palette.danger.text)
            if (filed) Text(stringResource(R.string.chat_tasks_message_filed), style = type.caption, color = palette.ink2)
            else if (open) persona.core.designsystem.DraftDecisionButtons(send = send, later = later, dismiss = dismiss, busy = busy,
                sendModifier = Modifier.testTag("assistant-draft-send-${item.id}"),
                laterModifier = Modifier.testTag("assistant-draft-later-${item.id}"),
                dismissModifier = Modifier.testTag("assistant-draft-dismiss-${item.id}"),
                edit = persona.core.designsystem.JAction(stringResource(if (editing) R.string.chat_tasks_message_edit_done
                    else R.string.chat_tasks_message_edit), onClick = { editing = !editing }),
                editModifier = Modifier.testTag("assistant-draft-edit-${item.id}"))
        }
    }
}

/** The assistant chat's tasks, for its lines (set by the chat page when it draws an assistant conversation). */
internal val LocalAssistantTaskHost = compositionLocalOf<AssistantTaskHost?> { null }
