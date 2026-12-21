package persona.feature.chat

import androidx.compose.animation.animateContentSize
import androidx.compose.foundation.background
import androidx.compose.foundation.border
import androidx.compose.foundation.clickable
import androidx.compose.foundation.layout.Arrangement
import androidx.compose.foundation.layout.Column
import androidx.compose.foundation.layout.Row
import androidx.compose.foundation.layout.fillMaxWidth
import androidx.compose.foundation.layout.heightIn
import androidx.compose.foundation.layout.padding
import androidx.compose.material3.Text
import androidx.compose.runtime.*
import androidx.compose.ui.Alignment
import androidx.compose.ui.Modifier
import androidx.compose.ui.draw.clip
import androidx.compose.ui.platform.LocalContext
import androidx.compose.ui.platform.LocalResources
import androidx.compose.ui.platform.testTag
import androidx.compose.ui.res.stringResource
import androidx.compose.ui.semantics.Role
import androidx.compose.ui.semantics.semantics
import androidx.compose.ui.semantics.stateDescription
import androidx.compose.ui.text.style.TextOverflow
import androidx.lifecycle.compose.collectAsStateWithLifecycle
import persona.core.contracts.SessionKey
import persona.core.contracts.Todo
import persona.core.contracts.TodoAsk
import persona.core.contracts.api.AskAnswer
import persona.core.contracts.api.TaskAnswerDelivery
import persona.core.contracts.api.TodoAnswerDeliveryRecord
import persona.core.contracts.api.TodoAnswerDeliveryStatus
import persona.core.contracts.api.hubCodedFailure
import persona.core.designsystem.*
import persona.core.domain.tasks.AskDefault
import persona.core.domain.tasks.AskResponse
import persona.core.domain.tasks.asked
import persona.core.domain.tasks.buildDecisionDiscussionQuote
import persona.core.domain.tasks.directionAskTarget
import persona.core.domain.tasks.blockedChoice
import persona.core.domain.tasks.blockedDecisionChoice
import persona.core.domain.tasks.blockedDecisionTerminal
import persona.core.domain.tasks.confirmsOptions
import persona.core.domain.tasks.decisionOptions
import persona.core.domain.tasks.fallback
import persona.core.domain.tasks.fixedResponses
import persona.core.domain.tasks.isExecutionPermissionChanged
import persona.core.domain.tasks.isRecordedDeliveryRefusal
import persona.core.domain.tasks.recordedDeliveryRefusalReason

/** What the row says once its round was answered from here. */
private sealed interface DecisionAnswered {
    data class Chosen(val option: String) : DecisionAnswered
    data object Pending : DecisionAnswered
    data object RecordedForSupervisor : DecisionAnswered
    data object Responded : DecisionAnswered

    /** Answered somewhere else meanwhile: the hub took nothing from here. */
    data object Handled : DecisionAnswered
}

private data class BlockedRefusalState(
    val choice: String,
    val retryAnswer: AskAnswer? = null,
    val retryDone: DecisionAnswered? = null,
    val dialog: String? = null,
    val reason: String? = null,
    val terminal: SessionKey? = null,
)

/**
 * A decision answered on its row (#3804, docs/assistant/todos.md "Decisions the owner can answer"; the web's DecisionRow):
 * what is to be decided, where the task came from and stands in one line, each option with what it leads to (the
 * recommended one first and marked, and each option row directly clickable to choose or confirm it), what happens when
 * nobody answers, then the options as buttons, "Other…" (opens the task to answer in words) and a menu with the options
 * that do not fit and the fixed answers. An option of a step that cannot be undone or that others will see takes two
 * presses: the first arms it ("Confirm: <option>" on the action bar and "Tap again to confirm" on the option row). Every
 * answer goes through the accept route with the round the owner read.
 */
@Composable
internal fun TaskDecisionAnswers(
    todo: Todo,
    ask: TodoAsk,
    host: AssistantTaskHost,
    enabled: Boolean = true,
    onOpen: (() -> Unit)? = null,
    onExpandedChange: ((Boolean) -> Unit)? = null,
) {
    val options = ask.decisionOptions
    val busy by host.tasks.busy.collectAsStateWithLifecycle()
    val answerDeliveries by host.tasks.todoAnswerDeliveries.collectAsStateWithLifecycle()
    val trackedDelivery = if (ask.askedAt.isNotBlank()) {
        answerDeliveries[TodoAnswerDeliveryRecord.roundKeyOf(todo.id, ask.askedAt)]
    } else null
    val sending = "accept:${todo.id}" in busy
    val resources = LocalResources.current
    val locale = LocalizedFormats.locale(LocalContext.current)
    val haptics = rememberHaptics()
    var armed by remember(todo.id, ask) { mutableStateOf<Int?>(null) }
    var answered by remember(todo.id, ask.askedAt) { mutableStateOf<DecisionAnswered?>(null) }
    var refusal by remember(todo.id, ask.askedAt) { mutableStateOf<BlockedRefusalState?>(null) }
    var lastSubmitted by remember(todo.id, ask.askedAt) { mutableStateOf<Pair<AskAnswer, DecisionAnswered>?>(null) }
    var lastSubmittedLabel by remember(todo.id, ask.askedAt) { mutableStateOf<String?>(null) }
    var declining by remember(todo.id, ask.askedAt) { mutableStateOf(false) }
    var failure by remember(todo.id, ask) { mutableStateOf<String?>(null) }
    var changed by remember(todo.id, ask) { mutableStateOf(false) }
    var permissionChanged by remember(todo.id, ask.askedAt) { mutableStateOf(false) }
    val executionOverrides = remember(todo.id, ask.askedAt, options.map { it.executionPermission?.revision }) {
        mutableStateMapOf<Int, String>()
    }
    var expanded by remember(todo.id, ask.askedAt) { mutableStateOf(false) }
    var questionOverflow by remember(todo.id, ask.askedAt, ask.asked) { mutableStateOf(false) }
    var backgroundOverflow by remember(todo.id, ask.askedAt, ask.background) { mutableStateOf(false) }
    var waitsOverflow by remember(todo.id, ask.askedAt, ask.costOfWaiting, ask.fallback) { mutableStateOf(false) }
    val optionOverflow = remember(todo.id, ask.askedAt, options) { mutableStateMapOf<Int, Boolean>() }
    val hasOverflow = questionOverflow || backgroundOverflow || waitsOverflow || optionOverflow.values.any { it }
    val kept = ask.blockedChoice
        ?: todo.blockedDecisionChoice()
        ?: refusal?.choice?.takeIf(String::isNotBlank)
        ?: trackedDelivery?.takeIf { it.status == TodoAnswerDeliveryStatus.RecordedRefused }?.chosen?.takeIf(String::isNotBlank)
    val isBlockedOrRefused = kept != null || refusal != null || trackedDelivery?.status == TodoAnswerDeliveryStatus.RecordedRefused
    val terminalTarget = refusal?.terminal
        ?: trackedDelivery?.terminal
        ?: todo.blockedDecisionTerminal()
        ?: host.tasks.lead(todo, host.sessions)?.key
    LaunchedEffect(trackedDelivery?.status, trackedDelivery?.updatedAt) {
        val settled = trackedDelivery ?: return@LaunchedEffect
        when (settled.status) {
            TodoAnswerDeliveryStatus.Delivered -> {
                if (answered == DecisionAnswered.Pending || refusal != null) {
                    refusal = null
                    answered = lastSubmitted?.second
                        ?: settled.chosen?.takeIf(String::isNotBlank)?.let(DecisionAnswered::Chosen)
                        ?: DecisionAnswered.Responded
                }
            }
            TodoAnswerDeliveryStatus.RecordedForSupervisor -> {
                if (answered == DecisionAnswered.Pending || refusal != null) {
                    refusal = null
                    answered = DecisionAnswered.RecordedForSupervisor
                }
            }
            TodoAnswerDeliveryStatus.RecordedRefused -> {
                if (answered == DecisionAnswered.Pending) {
                    answered = null
                }
                if (answered == null) {
                    refusal = BlockedRefusalState(
                        choice = settled.chosen?.takeIf(String::isNotBlank)
                            ?: lastSubmittedLabel
                            ?: refusal?.choice
                            ?: "",
                        retryAnswer = lastSubmitted?.first ?: refusal?.retryAnswer,
                        retryDone = lastSubmitted?.second ?: refusal?.retryDone,
                        dialog = settled.dialog,
                        reason = settled.reason,
                        terminal = settled.terminal,
                    )
                }
            }
            TodoAnswerDeliveryStatus.Pending -> {
                refusal = null
            }
        }
    }
    val trackedAnswered = when (trackedDelivery?.status) {
        TodoAnswerDeliveryStatus.Pending -> DecisionAnswered.Pending
        TodoAnswerDeliveryStatus.Delivered ->
            lastSubmitted?.second
                ?: trackedDelivery.chosen?.takeIf(String::isNotBlank)?.let(DecisionAnswered::Chosen)
                ?: DecisionAnswered.Responded
        TodoAnswerDeliveryStatus.RecordedForSupervisor -> DecisionAnswered.RecordedForSupervisor
        TodoAnswerDeliveryStatus.RecordedRefused, null -> null
    }
    val effectiveAnswered = answered ?: trackedAnswered
    val latestOnExpandedChange by rememberUpdatedState(onExpandedChange)
    LaunchedEffect(expanded) { latestOnExpandedChange?.invoke(expanded) }
    DisposableEffect(todo.id, ask.askedAt) { onDispose { latestOnExpandedChange?.invoke(false) } }
    val palette = PersonaTheme.palette
    val type = PersonaTheme.type
    val rowInteractive = enabled && !sending && effectiveAnswered == null
    val rowAlpha = when {
        !enabled || sending -> 0.45f
        effectiveAnswered != null -> 0.65f
        else -> 1f
    }
    val rowShape = PersonaTheme.shapes.controlShape
    val wellFill = if (palette.sunken == palette.surface) palette.surfaceStrong else palette.sunken
    val tapToConfirm = stringResource(R.string.chat_decision_tap_to_confirm)

    fun answerDisplayLabel(answer: AskAnswer): String = when (answer) {
        is AskAnswer.Option -> answer.label
        is AskAnswer.Response -> when (answer.code) {
            AskResponse.DecideYourself.code -> resources.getString(R.string.chat_decision_decide_yourself)
            AskResponse.NotWhatIAsked.code -> resources.getString(R.string.chat_decision_not_what_i_asked)
            AskResponse.ExplainFirst.code -> resources.getString(R.string.chat_decision_explain_first)
            else -> answer.code
        }
    }

    fun answer(answer: AskAnswer, done: DecisionAnswered) {
        val displayLabel = answerDisplayLabel(answer)
        lastSubmitted = answer to done
        lastSubmittedLabel = displayLabel
        failure = null; changed = false; permissionChanged = false; declining = false
        host.tasks.answerTaskWithDelivery(
            todo = todo,
            answer = answer,
            onError = { err ->
                if (isExecutionPermissionChanged(err)) {
                    armed = null
                    executionOverrides.clear()
                    permissionChanged = true
                } else if (isRecordedDeliveryRefusal(err)) {
                    val coded = hubCodedFailure(err)
                    val term = if (!coded?.machineId.isNullOrBlank() && !coded?.sessionId.isNullOrBlank()) {
                        SessionKey(coded!!.machineId!!, coded.sessionId!!)
                    } else null
                    refusal = BlockedRefusalState(
                        choice = displayLabel,
                        retryAnswer = answer,
                        retryDone = done,
                        dialog = coded?.dialog,
                        reason = recordedDeliveryRefusalReason(err),
                        terminal = term,
                    )
                    armed = null
                } else {
                    failure = operationFeedback(err).text.resolve(resources)
                }
            },
            onChanged = { changed = true },
            onDone = { taken, delivery ->
                armed = null
                if (taken && delivery == TaskAnswerDelivery.RecordedRefused) {
                    val settled = host.tasks.answerDeliveryFor(todo.id, ask.askedAt)
                    answered = null
                    refusal = BlockedRefusalState(
                        choice = settled?.chosen?.takeIf(String::isNotBlank) ?: displayLabel,
                        retryAnswer = answer,
                        retryDone = done,
                        dialog = settled?.dialog,
                        reason = settled?.reason,
                        terminal = settled?.terminal,
                    )
                } else {
                    refusal = null
                    answered = when {
                        !taken -> DecisionAnswered.Handled
                        delivery == TaskAnswerDelivery.Pending -> DecisionAnswered.Pending
                        delivery == TaskAnswerDelivery.RecordedForSupervisor -> DecisionAnswered.RecordedForSupervisor
                        else -> done
                    }
                }
            },
        )
    }
    fun declineBlocked() {
        if (!rowInteractive) return
        failure = null; changed = false; declining = true
        host.tasks.declineBlockedAsk(
            todo = todo,
            onError = { err ->
                declining = false
                failure = operationFeedback(err).text.resolve(resources)
            },
            onChanged = {
                declining = false
                changed = true
            },
            onDone = { taken, _ ->
                declining = false
                answered = if (taken) DecisionAnswered.RecordedForSupervisor else DecisionAnswered.Handled
            },
        )
    }
    fun executionChoiceFor(index: Int): ExecutionPermissionChoice? {
        val ep = options.getOrNull(index)?.executionPermission ?: return null
        return ExecutionPermissionChoice(
            effectiveMode = ep.mode,
            source = ep.source,
            roleLabel = ep.roleLabel?.takeIf(String::isNotBlank) ?: ep.roleHandle?.takeIf(String::isNotBlank),
            runtimeLine = formatExecutionRuntimeLine(
                machineName = ep.machine?.takeIf(String::isNotBlank)?.let(host.machineName),
                host = ep.host,
                agent = ep.agent,
                launcher = ep.launcher,
            ),
            workspace = ep.workspace?.takeIf(String::isNotBlank),
            allowedModes = ep.allowedModes,
            reason = ep.reason,
            overrideMode = executionOverrides[index],
            revision = ep.revision,
        )
    }
    fun choose(index: Int) {
        if (!rowInteractive) return
        val exec = executionChoiceFor(index)
        if (exec?.isBlocked == true) return
        if (ask.confirmsOptions && armed != index) { armed = index; return }
        val option = options[index]
        val answer = if (exec != null) {
            AskAnswer.Option(
                label = option.label,
                executionMode = exec.selectedMode,
                executionRevision = exec.revision,
            )
        } else {
            AskAnswer.Option(option.label)
        }
        answer(answer, DecisionAnswered.Chosen(option.label))
    }
    // Another way to answer: the task's own page from a list; on that page, the composer routed to the task.
    val other = onOpen ?: { host.tasks.setRoute(host.conversation, todo.id); host.sheet.value = null }

    // Ask in the direction conversation that owns this task (#33365): the hub names the leader conversation in the
    // card action's target. The quote is prefilled without sending; the decision stays pending.
    val directionTarget = ask.directionAskTarget()
    val askDirection: JAction? = if (directionTarget != null && host.onAskDecisionInChat != null) {
        JAction(
            stringResource(R.string.chat_decision_ask_direction),
            subtitle = stringResource(R.string.chat_decision_ask_direction_detail),
            enabled = enabled,
            onClick = {
                val recommended = ask.recommend?.takeIf(String::isNotBlank)
                    ?: ask.decisionOptions.firstOrNull()?.label.orEmpty()
                val recommendedLine = if (recommended.isNotBlank()) {
                    resources.getString(R.string.chat_tray_recommended, recommended)
                } else ""
                val quote = buildDecisionDiscussionQuote(
                    todoId = todo.id,
                    todoTitle = todo.title,
                    ask = ask,
                    recommendedLine = recommendedLine,
                    discussionContext = resources.getString(R.string.chat_decision_discussion_context),
                )
                host.onAskDecisionInChat!!.invoke(directionTarget, quote)
            },
        )
    } else null

    // The compact padding keeps the answers in reach in the tray, whose height is bounded.
    JCard(Modifier.fillMaxWidth().testTag("assistant-task-decision-${todo.id}"), padding = Tokens.Space.m) {
        Column(
            modifier = Modifier.animateContentSize(PersonaTheme.motion.size()),
            verticalArrangement = Arrangement.spacedBy(Tokens.Space.s),
        ) {
            if (onOpen != null) Text(todo.title, style = type.caption, color = palette.ink2, maxLines = 1, overflow = TextOverflow.Ellipsis)
            Text(
                cardLinkAnnotatedString(ask.asked, inlineCodeStyle = true),
                Modifier.testTag("decision-question"),
                style = type.bodyStrong,
                color = palette.ink,
                maxLines = if (expanded) Int.MAX_VALUE else 5,
                overflow = TextOverflow.Ellipsis,
                onTextLayout = { if (!expanded) questionOverflow = it.hasVisualOverflow },
            )
            ask.background?.takeIf(String::isNotBlank)?.let {
                Text(
                    cardLinkAnnotatedString(it),
                    Modifier.testTag("decision-background"),
                    style = type.caption,
                    color = palette.ink2,
                    maxLines = if (expanded) Int.MAX_VALUE else 2,
                    overflow = TextOverflow.Ellipsis,
                    onTextLayout = { result -> if (!expanded) backgroundOverflow = result.hasVisualOverflow },
                )
            }
            if (ask.forBriefing) ForBriefingMark()
            TodoCardLinks(ask.links, ask.link)
            if (!isBlockedOrRefused) {
                Column(verticalArrangement = Arrangement.spacedBy(Tokens.Space.sm)) {
                    options.forEachIndexed { index, option ->
                        val isArmed = ask.confirmsOptions && armed == index && effectiveAnswered == null
                        val rowFill = if (isArmed) palette.accentSoft else wellFill
                        val rowBorder = if (isArmed) palette.accent else palette.line
                        val rowBorderWidth = if (isArmed) Tokens.Size.lineMedium else Tokens.Size.line
                        Column(
                            modifier = Modifier
                                .fillMaxWidth()
                                .heightIn(min = Tokens.MinTouch.android)
                                .testTag("decision-leads-$index")
                                .stableAlpha(rowAlpha)
                                .clip(rowShape)
                                .background(rowFill)
                                .border(rowBorderWidth, rowBorder, rowShape)
                                .clickable(enabled = rowInteractive, role = Role.Button, onClick = haptics.tapped { choose(index) })
                                .semantics { if (isArmed) stateDescription = tapToConfirm }
                                .padding(horizontal = Tokens.Space.m, vertical = Tokens.Space.s),
                            verticalArrangement = Arrangement.spacedBy(Tokens.Space.xxs, Alignment.CenterVertically),
                        ) {
                            Row(verticalAlignment = Alignment.CenterVertically, horizontalArrangement = Arrangement.spacedBy(Tokens.Space.s)) {
                                ExactLinkTouchBounds {
                                    Text(
                                        cardLinkAnnotatedString(option.label),
                                        Modifier.weight(1f, fill = false),
                                        style = type.callout,
                                        color = palette.ink,
                                        maxLines = if (expanded) Int.MAX_VALUE else 2,
                                        overflow = TextOverflow.Ellipsis,
                                        onTextLayout = { result -> if (!expanded) optionOverflow[index * 2] = result.hasVisualOverflow },
                                    )
                                }
                                if (index == 0) JTag(stringResource(R.string.chat_decision_recommended))
                            }
                            option.leadsTo?.takeIf { it.isNotBlank() && option.executionPermission == null }?.let {
                                ExactLinkTouchBounds {
                                    Text(
                                        cardLinkAnnotatedString(it),
                                        style = type.caption,
                                        color = palette.ink2,
                                        maxLines = if (expanded) Int.MAX_VALUE else 2,
                                        overflow = TextOverflow.Ellipsis,
                                        onTextLayout = { result -> if (!expanded) optionOverflow[index * 2 + 1] = result.hasVisualOverflow },
                                    )
                                }
                            }
                            executionChoiceFor(index)?.let { execChoice ->
                                ExecutionPermissionBox(
                                    choice = execChoice,
                                    enabled = rowInteractive,
                                    onSelectMode = { mode ->
                                        if (mode.isNullOrBlank()) executionOverrides.remove(index)
                                        else executionOverrides[index] = mode
                                    },
                                    testTagPrefix = "decision-exec-perm-$index",
                                )
                            }
                            if (isArmed) {
                                Text(tapToConfirm, Modifier.testTag("decision-leads-confirm-$index"), style = type.labelSmall,
                                    color = palette.accent, maxLines = 1, overflow = TextOverflow.Ellipsis)
                            }
                        }
                    }
                }
            }
            val fallback = when (val default = ask.fallback) {
                is AskDefault.TakenAt -> stringResource(R.string.chat_decision_default_at,
                    LocalizedFormats.format(default.at, LocalizedFormats.MONTH_DAY_TIME, locale))
                AskDefault.Never -> stringResource(R.string.chat_decision_default_never)
                null -> null
            }
            // what happens when nobody answers, then what waiting costs: one quiet line
            val cost = ask.costOfWaiting?.takeIf(String::isNotBlank)?.let { stringResource(R.string.chat_decision_cost, it) }
            val waits = if (fallback != null && cost != null) stringResource(persona.core.designsystem.R.string.designsystem_core_dot_joined, fallback, cost)
                else fallback ?: cost
            waits?.let {
                Text(
                    it,
                    Modifier.testTag("decision-default"),
                    style = type.caption,
                    color = palette.ink2,
                    maxLines = if (expanded) Int.MAX_VALUE else 3,
                    overflow = TextOverflow.Ellipsis,
                    onTextLayout = { result -> if (!expanded) waitsOverflow = result.hasVisualOverflow },
                )
            }
            if (hasOverflow || expanded) {
                JTextButton(
                    text = stringResource(
                        if (expanded) persona.core.designsystem.R.string.designsystem_show_less
                        else persona.core.designsystem.R.string.designsystem_show_full_text,
                    ),
                    onClick = { expanded = !expanded },
                    modifier = Modifier.testTag("decision-expand-toggle"),
                )
            }
            failure?.let {
                Text(
                    stringResource(R.string.chat_decision_failed, it),
                    Modifier.testTag("decision-failure"),
                    style = type.caption,
                    color = palette.danger.text,
                )
            }
            if (permissionChanged) JNotice(
                stringResource(persona.core.designsystem.R.string.designsystem_perm_changed_notice),
                status = Status.NeedsYou,
                modifier = Modifier.testTag("decision-perm-changed"),
            )
            if (changed) Text(stringResource(R.string.chat_tray_accept_changed), style = type.caption, color = palette.cautionText)
            when (val done = effectiveAnswered) {
                null -> {
                    if (isBlockedOrRefused) {
                        val chosenText = kept.orEmpty()
                        val retryAnswer = refusal?.retryAnswer
                            ?: lastSubmitted?.first
                            ?: chosenText.takeIf(String::isNotBlank)?.let(AskAnswer::Option)
                        val retryDone = refusal?.retryDone
                            ?: lastSubmitted?.second
                            ?: DecisionAnswered.Chosen(chosenText)
                        BlockedRoundSection(
                            chosen = chosenText,
                            dialog = refusal?.dialog ?: trackedDelivery?.dialog,
                            reason = refusal?.reason ?: trackedDelivery?.reason,
                            enabled = enabled,
                            sendingAgain = sending && !declining,
                            declining = sending && declining,
                            onSendAgain = retryAnswer?.let { retry -> { answer(retry, retryDone) } },
                            onOpenTerminal = if (terminalTarget != null && host.onOpenTerminal != null) {
                                { host.onOpenTerminal.invoke(terminalTarget) }
                            } else null,
                            onDontHandle = ::declineBlocked,
                            testTagPrefix = "decision-blocked",
                        )
                    } else {
                        // a fixed answer given before (it still waits: Persona is to ask again with the background)
                        if (!ask.response.isNullOrBlank()) Text(stringResource(R.string.chat_decision_responded), style = type.caption, color = palette.ink2,
                            maxLines = 1, overflow = TextOverflow.Ellipsis)
                        DecisionAnswers(
                            options = options.mapIndexed { index, option ->
                                val exec = executionChoiceFor(index)
                                JAction(
                                    if (armed == index) stringResource(R.string.chat_decision_confirm, option.label) else option.label,
                                    subtitle = if (option.executionPermission == null) option.leadsTo?.takeIf(String::isNotBlank) else null,
                                    enabled = enabled && exec?.isBlocked != true,
                                ) { choose(index) }
                            },
                            other = JAction(stringResource(R.string.chat_decision_other), enabled = enabled, onClick = other),
                            more = buildList {
                                askDirection?.let(::add)
                                ask.fixedResponses.forEach { response ->
                                    val (label, detail) = when (response) {
                                        AskResponse.DecideYourself -> R.string.chat_decision_decide_yourself to R.string.chat_decision_decide_yourself_detail
                                        AskResponse.NotWhatIAsked -> R.string.chat_decision_not_what_i_asked to R.string.chat_decision_not_what_i_asked_detail
                                        AskResponse.ExplainFirst -> R.string.chat_decision_explain_first to R.string.chat_decision_explain_first_detail
                                    }
                                    add(JAction(stringResource(label), subtitle = stringResource(detail), enabled = enabled) {
                                        answer(AskAnswer.Response(response.code), DecisionAnswered.Responded)
                                    })
                                }
                                // ending the task without an answer stays possible, as before the options (#3038)
                                add(JAction(stringResource(R.string.chat_tray_finish_now), enabled = enabled, separatorBefore = true) {
                                    failure = null; changed = false
                                    host.tasks.finishTaskNow(todo, { failure = operationFeedback(it).text.resolve(resources) }, { changed = true })
                                })
                            },
                            overflowLabel = stringResource(R.string.chat_decision_more), modifier = Modifier.testTag("decision-answers"), busy = sending,
                        )
                        DecisionSecondOpinionSection(
                            todoId = todo.id,
                            title = todo.title,
                            ask = ask,
                            manager = todo.manager ?: host.manager,
                            reviewApi = host.review,
                            enabled = enabled && !sending,
                        )
                        if (sending) JSpinner()
                    }
                }
                else -> Text(when (done) {
                    is DecisionAnswered.Chosen -> stringResource(R.string.chat_decision_chosen, done.option)
                    DecisionAnswered.Pending -> stringResource(persona.core.designsystem.R.string.designsystem_blocked_round_pending_delivery)
                    DecisionAnswered.RecordedForSupervisor -> stringResource(persona.core.designsystem.R.string.designsystem_blocked_round_handed_to_supervisor)
                    DecisionAnswered.Responded -> stringResource(R.string.chat_decision_responded)
                    DecisionAnswered.Handled -> stringResource(R.string.chat_decision_handled)
                }, Modifier.testTag("decision-done"), style = type.callout, color = palette.ink2, maxLines = 2, overflow = TextOverflow.Ellipsis)
            }
        }
    }
}
