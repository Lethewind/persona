package persona.feature.chat

import androidx.compose.foundation.background
import androidx.compose.foundation.border
import androidx.compose.foundation.layout.Arrangement
import androidx.compose.foundation.layout.Box
import androidx.compose.foundation.layout.Column
import androidx.compose.foundation.layout.Row
import androidx.compose.foundation.layout.heightIn
import androidx.compose.foundation.layout.padding
import androidx.compose.foundation.layout.size
import androidx.compose.foundation.shape.CircleShape
import androidx.compose.material3.Text
import androidx.compose.runtime.Composable
import androidx.compose.runtime.LaunchedEffect
import androidx.compose.runtime.getValue
import androidx.compose.runtime.key
import androidx.compose.runtime.remember
import androidx.compose.ui.Alignment
import androidx.compose.ui.Modifier
import androidx.compose.ui.draw.clip
import androidx.compose.ui.platform.testTag
import androidx.compose.ui.res.stringResource
import androidx.compose.ui.semantics.semantics
import androidx.compose.ui.text.font.FontWeight
import androidx.compose.ui.text.style.TextOverflow
import androidx.lifecycle.compose.collectAsStateWithLifecycle
import java.time.Instant
import java.time.ZoneId
import persona.core.contracts.CoreText
import persona.core.contracts.Session
import persona.core.contracts.SessionKey
import persona.core.contracts.UsageLimitWhen
import persona.core.designsystem.JAgentAvatar
import persona.core.designsystem.JCard
import persona.core.designsystem.JIcon
import persona.core.designsystem.JStatusDot
import persona.core.designsystem.LocalizedFormats
import persona.core.designsystem.PersonaTheme
import persona.core.designsystem.Status
import persona.core.designsystem.Tokens
import persona.core.designsystem.currentLocale
import persona.core.designsystem.icons.PersonaIcons
import persona.core.designsystem.text
import persona.core.domain.lines.ApiErrorInfo
import persona.core.domain.tasks.AgentHandoff
import persona.core.domain.tasks.DispatchHint
import persona.core.domain.tasks.HandoffWake
import persona.core.domain.tasks.HandoffTodoSync
import persona.core.domain.tasks.PlannedHandoff
import persona.core.domain.tasks.PrerequisiteWait
import persona.core.domain.tasks.StartCause
import persona.core.domain.tasks.StartFailurePlain
import persona.core.domain.tasks.earlierAgentState
import persona.core.domain.tasks.effectiveDoneAt
import persona.core.domain.tasks.feedWake
import persona.core.domain.tasks.startFailurePlain
import persona.core.domain.tasks.taskHandoffs
import persona.core.domain.tasks.triageStatus

/**
 * The cards of one dispatch (#5110, the web's `HandoffCards`): one per Agent, no heading over them. A card with an
 * Agent opens that Agent's page; before an Agent is up it opens the task.
 */
@Composable
internal fun DispatchHandoffCards(hint: DispatchHint, host: AssistantTaskHost) {
    val todos by host.tasks.todos.collectAsStateWithLifecycle()
    val plans by host.tasks.plans.collectAsStateWithLifecycle()
    val todosById = remember(todos) { todos.associateBy { it.id } }
    val ready by host.tasks.todosReady.collectAsStateWithLifecycle()
    val history by host.tasks.todoHistory.collectAsStateWithLifecycle()
    val writeSeq by host.tasks.todoWriteSeq.collectAsStateWithLifecycle()
    val refreshing by host.tasks.todoRefreshing.collectAsStateWithLifecycle()
    val legacyConfirmed by host.tasks.todoLegacyConfirmed.collectAsStateWithLifecycle()
    val legacyVersion by host.tasks.todoLegacyVersion.collectAsStateWithLifecycle()
    val missingKey = hint.tasks.mapNotNull { it.todoId }.distinct().joinToString("|")
    LaunchedEffect(missingKey) {
        for (task in hint.tasks) host.tasks.ensureTodo(task.todoId, task.todoWriteSeq)
    }
    val handoffs = key(legacyVersion) {
        hint.tasks.flatMap { task ->
            val todo = task.todoId?.let(todosById::get)
            taskHandoffs(
                todo,
                PlannedHandoff(
                    key = task.key ?: task.todoId ?: task.title,
                    title = task.title,
                    error = task.error,
                    todoId = task.todoId,
                    todoWriteSeq = task.todoWriteSeq,
                    placementWait = task.placementWait,
                    binding = task.binding,
                    prerequisiteWait = task.prerequisiteWait,
                    tenure = task.tenure,
                    successor = task.successor,
                ),
                feedWake(task.wake),
                plans,
                ready,
                hasOlderTodos = history.managers.isNotEmpty(),
                sync = HandoffTodoSync(
                    loaded = ready,
                    syncedWriteSeq = writeSeq,
                    refreshPending = refreshing,
                    legacyRefetchDone = task.todoId != null && task.todoId in legacyConfirmed,
                    legacyElapsedMs = task.todoId?.let { host.tasks.missingElapsedMs(it) } ?: 0L,
                ),
                todosById = todosById,
                sessionLookup = { key -> host.sessions.firstOrNull { session -> session.key == key } },
            )
        }
    }
    AgentHandoffCards(handoffs, host, Modifier.testTag("assistant-dispatch-hint"))
}

/** One card per hand-off, stacked. [cardTag] is on each card. */
@Composable
internal fun AgentHandoffCards(handoffs: List<AgentHandoff>, host: AssistantTaskHost, modifier: Modifier = Modifier, cardTag: String = "handoff-card") {
    if (handoffs.isEmpty()) return
    Column(modifier, verticalArrangement = Arrangement.spacedBy(Tokens.Space.s)) {
        handoffs.forEach { AgentHandoffCard(it, host, Modifier.testTag(cardTag)) }
    }
}

/** Hand-off card aligned with Web `HandoffCard`: 28dp Agent avatar with status badge, title + wake badge, compact metadata, status word, and open icon. */
@Composable
internal fun AgentHandoffCard(handoff: AgentHandoff, host: AssistantTaskHost, modifier: Modifier = Modifier) {
    val palette = PersonaTheme.palette
    val todos by host.tasks.todos.collectAsStateWithLifecycle()
    val todo = handoff.todoId?.let { id -> todos.firstOrNull { it.id == id } }
    val session = handoff.machineId?.let { mid ->
        handoff.sessionId?.let { sid -> host.sessions.firstOrNull { it.machineId == mid && it.sessionId == sid } }
    }
    val agent = !handoff.machineId.isNullOrBlank() && !handoff.sessionId.isNullOrBlank()
    val closed = todo?.effectiveDoneAt { key -> host.sessions.firstOrNull { session -> session.key == key } } != null
    // An earlier plan's card is its own Agent only: the pipeline is the running plan's.
    val rolePipeline = todo?.rolePipeline?.takeIf { host.collaborationRolesEnabled && !handoff.superseded }
    val interactive = agent || handoff.todoId != null
    val open: (() -> Unit)? = if (!interactive) null else {
        {
            if (rolePipeline != null && todo != null) {
                openTask(host, todo)
            } else {
                val mid = handoff.machineId
                val sid = handoff.sessionId
                if (!mid.isNullOrBlank() && !sid.isNullOrBlank()) openAgent(host, SessionKey(mid, sid))
                else handoff.todoId?.let { openTask(host, it) }
            }
        }
    }
    val title = session?.title?.trim()?.takeIf { it.isNotEmpty() }
        ?: handoff.agentTitle?.trim()?.takeIf { it.isNotEmpty() }
        ?: handoff.title.ifBlank { stringResource(R.string.chat_tasks_default_title) }
    val identity = rememberHandoffAgentIdentity(handoff, session, todo, host, hasAgent = agent)
    val openForTurnErrors = agent && !closed && !handoff.superseded
    val ticking = agent && (!session?.turnError.isNullOrBlank() || identity.lastActiveAt != null)
    val now by rememberNow(60_000, ticking)
    val nowMs = now.toEpochMilli()
    val isUsageLimited = openForTurnErrors && session?.isUsageLimited(nowMs) == true
    val isInterrupted = openForTurnErrors && !isUsageLimited && session?.interrupted == true
    val over = agent && handoff.superseded && handoff.earlierAgentState(session, closed) == null
    val sessionStatus = if (over) Status.Idle else session?.status()
    val avatarStatus = when {
        isInterrupted || handoff.failure != null -> Status.Error
        isUsageLimited -> Status.NeedsYou
        over -> Status.Idle
        sessionStatus != null -> sessionStatus
        agent || (!handoff.ended && handoff.placementWait == null && handoff.prerequisiteWait == null) -> Status.Working
        else -> Status.Idle
    }
    val avatarWaiting = !isInterrupted && !isUsageLimited && (
        session?.backgroundWaiting == true ||
            (!agent && (handoff.placementWait != null || handoff.prerequisiteWait != null))
    )
    val avatarSpinning = !avatarWaiting && avatarStatus == Status.Working && !handoff.ended
    val showAvatar = !handoff.ended && handoff.failure == null && identity.avatarSpec != null
    val statusWord: Pair<String, androidx.compose.ui.graphics.Color>? = when {
        !agent -> null
        isUsageLimited -> stringResource(R.string.chat_usage_limit) to palette.cautionText
        isInterrupted -> stringResource(R.string.chat_exchange_interrupted) to palette.danger.text
        over -> CoreText.of(CoreText.Key.StateDone).text() to palette.ink2
        sessionStatus != null -> sessionStatus.localizedLabel to if (sessionStatus == Status.NeedsYou) palette.status(Status.NeedsYou).text else palette.ink2
        else -> null
    }
    val timeText = if (agent) {
        identity.lastActiveAt?.let { formatLastActive(it, now) } ?: stringResource(R.string.chat_handoff_not_active)
    } else {
        null
    }

    JCard(
        modifier.heightIn(min = Tokens.MinTouch.android).semantics(mergeDescendants = true) {},
        onClick = open,
        padding = Tokens.Space.l,
    ) {
        Row(verticalAlignment = Alignment.CenterVertically, horizontalArrangement = Arrangement.spacedBy(Tokens.Space.m)) {
            if (showAvatar && identity.avatarSpec != null) {
                JAgentAvatar(
                    spec = identity.avatarSpec,
                    status = avatarStatus,
                    modifier = Modifier.testTag("handoff-avatar"),
                    waiting = avatarWaiting,
                    spinning = avatarSpinning,
                    dimmed = session == null,
                )
            } else {
                Box(Modifier.size(Tokens.Size.wellXS).testTag("handoff-mark-fallback"), contentAlignment = Alignment.Center) {
                    when {
                        handoff.failure != null -> JIcon(
                            PersonaIcons.errorFilled,
                            contentDescription = null,
                            size = Tokens.Size.iconXS,
                            tint = palette.danger.dot,
                            decorative = true,
                        )
                        handoff.ended -> JStatusDot(Status.Idle, breathes = false)
                        avatarWaiting -> JIcon(
                            PersonaIcons.backgroundWaiting,
                            contentDescription = null,
                            size = Tokens.Size.iconXS,
                            tint = palette.ink3,
                            decorative = true,
                        )
                        else -> JStatusDot(avatarStatus, spinning = avatarSpinning, breathes = false)
                    }
                }
            }
            Column(Modifier.weight(1f), verticalArrangement = Arrangement.spacedBy(Tokens.Space.xs)) {
                Row(verticalAlignment = Alignment.CenterVertically, horizontalArrangement = Arrangement.spacedBy(Tokens.Space.s)) {
                    Text(
                        title,
                        Modifier.weight(1f, fill = false),
                        style = PersonaTheme.type.bodyStrong,
                        color = palette.ink,
                        maxLines = if (host.collaborationRolesEnabled) 2 else 1,
                        overflow = TextOverflow.Ellipsis,
                    )
                    HandoffBadge(handoff.wake)
                }
                ProgressAgentMetaLine(
                    bindingText = identity.bindingText,
                    machineName = identity.machineName,
                    machineOffline = identity.machineOffline,
                    timeText = timeText,
                    modifier = Modifier.testTag("handoff-agent-meta"),
                    bindingTag = "handoff-binding",
                    deviceTag = "handoff-device",
                    timeTag = "handoff-time",
                )
                HandoffDetailLine(handoff, session, agent, isUsageLimited, isInterrupted, nowMs)
                if (rolePipeline != null) {
                    val pipelineStopped = MainPipelineDockLogic.stoppedState(
                        rolePipeline,
                        todo?.triageStatus({ key -> host.sessions.firstOrNull { s -> s.key == key } }),
                    )
                    PipelineLaunchReceipt(rolePipeline, pipelineStopped)
                }
            }
            if (statusWord != null) {
                Text(
                    text = statusWord.first,
                    style = PersonaTheme.type.caption,
                    color = statusWord.second,
                    maxLines = 1,
                    softWrap = false,
                    overflow = TextOverflow.Ellipsis,
                )
            }
            if (interactive) JIcon(PersonaIcons.open, decorative = true, size = Tokens.Size.iconXS, tint = palette.ink2)
        }
    }
}

@Composable
private fun HandoffBadge(wake: HandoffWake) {
    val palette = PersonaTheme.palette
    val filled = wake != HandoffWake.Active
    val label = when (wake) {
        HandoffWake.Active -> stringResource(R.string.chat_handoff_wake_active)
        HandoffWake.Resumed -> stringResource(R.string.chat_handoff_wake_resumed)
        HandoffWake.Created -> stringResource(R.string.chat_new_agent_started)
    }.uppercase(currentLocale)
    Text(label, Modifier.clip(CircleShape)
        .background(if (filled) palette.ink else palette.surface)
        .then(if (filled) Modifier else Modifier.border(Tokens.Size.line, palette.ink, CircleShape))
        .padding(horizontal = Tokens.Space.s, vertical = Tokens.Space.xxs)
        .testTag("handoff-badge"),
        style = PersonaTheme.type.micro.copy(fontWeight = FontWeight.SemiBold),
        color = if (filled) palette.background else palette.ink, maxLines = 1, softWrap = false)
}

@Composable
private fun HandoffDetailLine(
    handoff: AgentHandoff,
    session: Session?,
    agent: Boolean,
    isUsageLimited: Boolean,
    isInterrupted: Boolean,
    nowMs: Long,
) {
    val palette = PersonaTheme.palette
    if (agent) {
        // a usage limit, the task still open: when it resets, in the caution color, not "Interrupted" (#8237)
        if (isUsageLimited && session != null) {
            Text(
                usageLimitCardLine(session, nowMs),
                Modifier.testTag("handoff-usage-limit"),
                style = PersonaTheme.type.caption,
                color = palette.cautionText,
                maxLines = 2,
                overflow = TextOverflow.Ellipsis,
            )
            return
        }
        // a turn the model service cut off, the task still open: said here, in the danger color (#8237)
        if (isInterrupted && session != null) {
            Text(
                interruptedLine(session.turnError),
                Modifier.testTag("handoff-interrupted"),
                style = PersonaTheme.type.caption,
                color = palette.danger.text,
                maxLines = 2,
                overflow = TextOverflow.Ellipsis,
            )
        }
        return
    }
    val failure = handoff.failure
    val placementWait = handoff.placementWait
    val prerequisiteWait = handoff.prerequisiteWait
    val (words, color) = when {
        failure != null -> startFailureCardLine(failure) to palette.danger.text
        handoff.closedUnstarted -> stringResource(R.string.chat_handoff_closed) to palette.ink3
        handoff.ended -> stringResource(R.string.chat_handoff_gone) to palette.ink3
        placementWait != null -> placementWait to palette.ink2
        prerequisiteWait != null -> prerequisiteWait.displayText() to palette.ink2
        else -> stringResource(R.string.chat_tasks_now_starting) to palette.ink3
    }
    Text(words, style = PersonaTheme.type.caption, color = color, maxLines = 2, overflow = TextOverflow.Ellipsis)
}

@Composable
internal fun PrerequisiteWait.displayText(): String =
    if (titles.isEmpty()) stringResource(R.string.chat_tasks_waiting_for_other_tasks)
    else stringResource(R.string.chat_tasks_waiting_for_named_tasks, titles.joinToString(stringResource(R.string.chat_tasks_list_separator)))

/** The hand-off card's line: "Didn't start: <why>", or the one sentence that asks to open the task. */
@Composable
internal fun startFailureCardLine(raw: String): String {
    val why = startFailureWhy(raw)
    return if (why == null) stringResource(R.string.chat_start_failed_details) else stringResource(R.string.chat_tasks_now_failed, why)
}

/** The Needs you row's line: the why alone, or the sentence that asks to open the task. */
@Composable
internal fun startFailureRowLine(raw: String): String = startFailureWhy(raw) ?: stringResource(R.string.chat_start_failed_details)

/** "Interrupted · <why>" in the danger color's words, or the word alone when the error has no sentence. */
@Composable
internal fun interruptedLine(error: String?): String {
    val why = interruptedWhy(error)
    return if (why.isEmpty()) stringResource(R.string.chat_exchange_interrupted) else stringResource(R.string.chat_handoff_interrupted, why)
}

/** The hand-off card's line for a usage limit: "Usage Limit · resets <time>", or the word alone when nothing says when. */
@Composable
internal fun usageLimitCardLine(session: Session, nowMs: Long): String {
    val clock = usageLimitClock(session, nowMs)
    return when (session.usageLimitWhen(nowMs)) {
        is UsageLimitWhen.Resets -> stringResource(R.string.chat_usage_limit_resets, clock)
        is UsageLimitWhen.Resumes -> stringResource(R.string.chat_usage_limit_resumes, clock)
        UsageLimitWhen.AfterReset -> stringResource(R.string.chat_usage_limit_resumes_after)
        null -> stringResource(R.string.chat_usage_limit)
    }
}

/** The In progress row's second line: the limit's reason, then when it resets (iOS `usageLimitWhen`). */
@Composable
internal fun usageLimitRowSubtitle(session: Session, nowMs: Long): String {
    val reason = session.turnError?.trim()?.takeIf { it.isNotEmpty() }
    val clock = usageLimitClock(session, nowMs)
    val whenText = when (session.usageLimitWhen(nowMs)) {
        is UsageLimitWhen.Resets -> stringResource(R.string.chat_usage_resets, clock)
        is UsageLimitWhen.Resumes -> stringResource(R.string.chat_usage_resumes, clock)
        UsageLimitWhen.AfterReset -> stringResource(R.string.chat_usage_resumes_after)
        null -> null
    }
    return listOfNotNull(reason, whenText).joinToString(" · ")
}

/** The clock of a usage limit: the time when that is today, the date as well on another day (iOS `usageLimitClock`). */
@Composable
private fun usageLimitClock(session: Session, nowMs: Long): String {
    val at = when (val part = session.usageLimitWhen(nowMs)) {
        is UsageLimitWhen.Resets -> part.at
        is UsageLimitWhen.Resumes -> part.at
        else -> return ""
    }
    val zone = ZoneId.systemDefault()
    val now = Instant.ofEpochMilli(nowMs)
    val today = at.atZone(zone).toLocalDate() == now.atZone(zone).toLocalDate()
    return LocalizedFormats.format(at, if (today) LocalizedFormats.TIME else LocalizedFormats.MONTH_DAY_TIME, currentLocale, zone)
}

/** The cut-off reason without the "Interrupted" word: the row already says that word. */
@Composable
internal fun interruptedWhy(error: String?): String {
    val parsed = ApiErrorInfo.parse(error)?.reason?.text()
    return parsed?.takeIf { it.isNotBlank() } ?: error?.trim().orEmpty()
}

@Composable
internal fun startFailureWhy(raw: String): String? = when (val plain = startFailurePlain(raw)) {
    is StartFailurePlain.Known -> stringResource(when (plain.cause) {
        StartCause.ConnectionLost -> R.string.chat_start_cause_connection
        StartCause.Offline -> R.string.chat_start_cause_offline
        StartCause.TimedOut -> R.string.chat_start_cause_timeout
        StartCause.NotAllowed -> R.string.chat_start_cause_denied
        StartCause.NeedsUpdate -> R.string.chat_start_cause_update
        StartCause.PermissionChanged -> R.string.chat_start_cause_permission
    })
    is StartFailurePlain.Sentence -> plain.text
    StartFailurePlain.Details -> null
}
