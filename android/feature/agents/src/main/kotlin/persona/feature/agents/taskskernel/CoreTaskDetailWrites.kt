package persona.feature.agents.taskskernel

import androidx.compose.foundation.layout.Arrangement
import androidx.compose.foundation.layout.Column
import androidx.compose.foundation.layout.ExperimentalLayoutApi
import androidx.compose.foundation.layout.FlowRow
import androidx.compose.foundation.layout.Row
import androidx.compose.foundation.layout.Spacer
import androidx.compose.foundation.layout.fillMaxWidth
import androidx.compose.foundation.layout.imePadding
import androidx.compose.foundation.layout.padding
import androidx.compose.foundation.layout.width
import androidx.compose.foundation.lazy.LazyListScope
import androidx.compose.material3.Text
import androidx.compose.runtime.Composable
import androidx.compose.runtime.LaunchedEffect
import androidx.compose.runtime.getValue
import androidx.compose.runtime.mutableStateMapOf
import androidx.compose.runtime.mutableStateOf
import androidx.compose.runtime.remember
import androidx.compose.runtime.rememberCoroutineScope
import androidx.compose.runtime.setValue
import androidx.compose.ui.Alignment
import androidx.compose.ui.Modifier
import androidx.compose.ui.platform.testTag
import androidx.compose.ui.res.stringResource
import androidx.compose.ui.text.style.TextOverflow
import androidx.lifecycle.compose.collectAsStateWithLifecycle
import kotlinx.coroutines.launch
import persona.core.contracts.Machine
import persona.core.contracts.Session
import persona.core.contracts.SessionKey
import persona.core.contracts.TodoAgent
import persona.core.contracts.TodoAsk
import persona.core.contracts.TodoDecision
import persona.core.contracts.api.AgentLauncher
import persona.core.contracts.api.CoreTaskAccept
import persona.core.contracts.api.CoreTaskDecisionInput
import persona.core.contracts.api.CoreTaskDetail
import persona.core.contracts.api.CoreTaskGate
import persona.core.contracts.api.CoreTaskLink
import persona.core.contracts.api.CoreTaskLinkInput
import persona.core.contracts.api.CoreTaskLinkRole
import persona.core.contracts.api.HandoffDeliveryStatus
import persona.core.contracts.api.TaskAddress
import persona.core.contracts.api.TaskAnswerDelivery
import persona.core.contracts.api.TodoAnswerDeliveryRecord
import persona.core.contracts.api.TodoAnswerDeliveryStatus
import persona.core.contracts.api.hubCodedFailure
import persona.core.contracts.generated.TaskID
import persona.core.contracts.generated.TodoAskAnswer
import persona.core.contracts.generated.TodoAskAnswerOutcome
import persona.core.contracts.generated.TodoAskAnswered
import persona.core.designsystem.BlockedRoundSection
import persona.core.designsystem.ExecutionPermissionBox
import persona.core.designsystem.ExecutionPermissionChoice
import persona.core.designsystem.FeedbackStyle
import persona.core.designsystem.formatExecutionRuntimeLine
import persona.core.designsystem.GroupPosition
import persona.core.designsystem.InlineTone
import persona.core.designsystem.RecordedAnswerDeliveryBanner
import persona.core.domain.tasks.ASK_DELIVERY_BLOCKED
import persona.core.domain.tasks.blockedChoice
import persona.core.domain.tasks.isExecutionPermissionChanged
import persona.core.domain.tasks.isRecordedDeliveryRefusal
import persona.core.domain.tasks.recordedDeliveryRefusalReason
import persona.core.designsystem.JButton
import persona.core.designsystem.JButtonKind
import persona.core.designsystem.JButtonSize
import persona.core.designsystem.JCard
import persona.core.designsystem.JDialog
import persona.core.designsystem.JGroupItem
import persona.core.designsystem.JIcon
import persona.core.designsystem.JIconButton
import persona.core.designsystem.JInlineStatus
import persona.core.designsystem.JNotice
import persona.core.designsystem.JRow
import persona.core.designsystem.JSectionHeader
import persona.core.designsystem.JSegment
import persona.core.designsystem.JSegmented
import persona.core.designsystem.JSheet
import persona.core.designsystem.JTag
import persona.core.designsystem.JTextButton
import persona.core.designsystem.JTextField
import persona.core.designsystem.LocalAppFeedback
import persona.core.designsystem.PersonaTheme
import persona.core.designsystem.Status
import persona.core.designsystem.Tokens
import persona.core.designsystem.Tone
import persona.core.designsystem.icons.PersonaIcons
import persona.feature.agents.R

/** Decision form mode: null [supersedes] records a new decision; non-null revises that decision. */
internal data class CoreTaskDecisionForm(val supersedes: TodoDecision? = null)

/** Local blocked-round state captured immediately on a `recorded: true` delivery refusal (#25289, #25571). */
internal data class CoreTaskBlockedRefusal(
    val askedAt: String,
    val choice: String,
    val dialog: String? = null,
    val reason: String? = null,
    val terminal: SessionKey? = null,
)

private enum class CoreTaskBlockedAction { Resending, Declining }

/** Mutable overlay visibility holder to keep [CoreTaskDetailScreen] well below Compose budgets. */
internal class CoreTaskDetailOverlayState {
    var menuOpen by mutableStateOf(false)
    var editOpen by mutableStateOf(false)
    var deleteOpen by mutableStateOf(false)
    var addBlockerOpen by mutableStateOf(false)
    var decisionForm by mutableStateOf<CoreTaskDecisionForm?>(null)
    var unlinkDecisionTarget by mutableStateOf<TodoDecision?>(null)
    var addLinkOpen by mutableStateOf(false)
    var removeLinkTarget by mutableStateOf<CoreTaskLink?>(null)
    var handoverOpen by mutableStateOf(false)
    var linkAgentOpen by mutableStateOf(false)
    var unlinkAgentTarget by mutableStateOf<TodoAgent?>(null)
    var blockedRefusal by mutableStateOf<CoreTaskBlockedRefusal?>(null)
}

/** Hosts [CoreTaskAskCard] with `recorded: true` refusal capture and terminal target resolution. */
@Composable
internal fun CoreTaskAskCardHost(
    address: TaskAddress,
    controller: CoreTasksController,
    ask: TodoAsk,
    agents: List<TodoAgent>,
    reviewAt: String?,
    isDecisionAsk: Boolean,
    canWrite: Boolean,
    busy: Boolean,
    overlays: CoreTaskDetailOverlayState,
    acceptedToast: String,
    fallbackError: String,
    onActionError: (String?) -> Unit,
    onAnsweredFeedback: (TodoAskAnswered, String, String?) -> Unit,
    onDismissDecision: () -> Unit,
    onOpenTerminal: ((SessionKey) -> Unit)?,
) {
    val scope = rememberCoroutineScope()
    val feedback = LocalAppFeedback.current
    val deliveries by controller.todoAnswerDeliveries.collectAsStateWithLifecycle()
    val deliveryRecord = deliveries[TodoAnswerDeliveryRecord.roundKeyOf(address.id.raw, ask.askedAt)]
    val pendingToast = stringResource(persona.core.designsystem.R.string.designsystem_recorded_answer_pending)
    val supervisorToast = stringResource(persona.core.designsystem.R.string.designsystem_recorded_answer_supervisor)
    val refusedToast = stringResource(persona.core.designsystem.R.string.designsystem_recorded_answer_refused)
    val changedPermissionError = stringResource(R.string.agents_perm_changed)
    val refusal = overlays.blockedRefusal?.takeIf { it.askedAt == ask.askedAt }
    val effectiveAsk = if (ask.blockedChoice == null && refusal != null && refusal.choice.isNotBlank()) {
        ask.copy(delivery = ASK_DELIVERY_BLOCKED, chosen = refusal.choice)
    } else ask
    val terminalTarget = refusal?.terminal
        ?: deliveryRecord?.terminal
        ?: ask.resumeTerminal
            ?.takeIf { it.machineId.raw.isNotBlank() && it.sessionId.raw.isNotBlank() }
            ?.let { SessionKey(it.machineId.raw, it.sessionId.raw) }
        ?: agents.firstOrNull { it.releasedAt.isNullOrBlank() && it.dismissedAt.isNullOrBlank() }?.key
    fun captureRefusal(err: Throwable, submittedChoice: String?, fallbackToRecommend: Boolean = false): Boolean {
        if (!isRecordedDeliveryRefusal(err)) return false
        val choice = submittedChoice?.takeIf(String::isNotBlank)
            ?: effectiveAsk.blockedChoice
            ?: ask.recommend?.takeIf { fallbackToRecommend && it.isNotBlank() }
            ?: ""
        val coded = hubCodedFailure(err)
        val term = if (!coded?.machineId.isNullOrBlank() && !coded?.sessionId.isNullOrBlank()) {
            SessionKey(coded!!.machineId!!, coded.sessionId!!)
        } else null
        overlays.blockedRefusal = CoreTaskBlockedRefusal(
            askedAt = ask.askedAt,
            choice = choice,
            dialog = coded?.dialog?.takeIf(String::isNotBlank),
            reason = recordedDeliveryRefusalReason(err),
            terminal = term,
        )
        return true
    }
    CoreTaskAskCard(
        ask = effectiveAsk,
        canWrite = canWrite,
        canDismiss = isDecisionAsk && reviewAt != null,
        busy = busy,
        onAccept = { input ->
            onActionError(null)
            scope.launch {
                val chosenLabel = input.option ?: ask.recommend
                controller.accept(address, input, chosenLabel = chosenLabel).onSuccess { acceptance ->
                    overlays.blockedRefusal = null
                    when (controller.effectiveDeliveryFor(address.id, input.askedAt, acceptance.toTaskAnswerDelivery())) {
                        TaskAnswerDelivery.Pending -> feedback?.notice(pendingToast, FeedbackStyle.Info)
                        TaskAnswerDelivery.RecordedForSupervisor -> feedback?.notice(supervisorToast, FeedbackStyle.Info)
                        TaskAnswerDelivery.RecordedRefused -> feedback?.notice(refusedToast, FeedbackStyle.Info)
                        TaskAnswerDelivery.Delivered -> feedback?.notice(acceptedToast, FeedbackStyle.Success)
                    }
                }.onFailure { err ->
                    if (isExecutionPermissionChanged(err)) {
                        onActionError(changedPermissionError)
                        controller.refresh()
                    } else if (!captureRefusal(err, chosenLabel, fallbackToRecommend = true)) {
                        onActionError(err.message?.takeIf(String::isNotBlank) ?: fallbackError)
                    }
                }
            }
        },
        onAnswerAsk = { askId, input ->
            onActionError(null)
            scope.launch {
                controller.answerAsk(address, askId, input, round = ask.askedAt).onSuccess { reply ->
                    overlays.blockedRefusal = null
                    onAnsweredFeedback(reply, askId, reviewAt)
                }.onFailure { err ->
                    if (isExecutionPermissionChanged(err)) {
                        onActionError(changedPermissionError)
                        controller.refresh()
                    } else if (!captureRefusal(err, input.option ?: input.text)) {
                        onActionError(err.message?.takeIf(String::isNotBlank) ?: fallbackError)
                    }
                }
            }
        },
        onAnswerAskText = { askId, text ->
            onActionError(null)
            val result = controller.answerAsk(address, askId, TodoAskAnswer(text = text), round = ask.askedAt)
            result.onSuccess { reply ->
                overlays.blockedRefusal = null
                onAnsweredFeedback(reply, askId, reviewAt)
            }.onFailure { err ->
                if (!captureRefusal(err, text.trim())) {
                    onActionError(err.message?.takeIf(String::isNotBlank) ?: fallbackError)
                }
            }
            result.isSuccess
        },
        onDismissDecision = onDismissDecision,
        onOpenTerminal = if (terminalTarget != null && onOpenTerminal != null) {
            { onOpenTerminal(terminalTarget) }
        } else null,
        onResendRecorded = if (canWrite && controller.canResendRecordedDelivery(address.id, ask.askedAt)) {
            {
                onActionError(null)
                scope.launch {
                    val result = controller.resendRecordedDelivery(address, ask.askedAt) ?: return@launch
                    result.onSuccess { delivery ->
                        overlays.blockedRefusal = null
                        when (delivery) {
                            TaskAnswerDelivery.Pending -> feedback?.notice(pendingToast, FeedbackStyle.Info)
                            TaskAnswerDelivery.RecordedForSupervisor -> feedback?.notice(supervisorToast, FeedbackStyle.Info)
                            TaskAnswerDelivery.RecordedRefused -> feedback?.notice(refusedToast, FeedbackStyle.Info)
                            TaskAnswerDelivery.Delivered -> feedback?.notice(acceptedToast, FeedbackStyle.Success)
                        }
                    }.onFailure { err ->
                        if (!captureRefusal(err, deliveryRecord?.chosen ?: refusal?.choice)) {
                            onActionError(err.message?.takeIf(String::isNotBlank) ?: fallbackError)
                        }
                    }
                }
            }
        } else null,
        blockedDialog = refusal?.dialog ?: deliveryRecord?.dialog,
        blockedReason = refusal?.reason ?: deliveryRecord?.reason,
        deliveryRecord = deliveryRecord,
        hasLocalRefusal = refusal != null,
    )
}

/** Emits toast feedback when a pending recorded answer settles via `todo_send_state` (`Delivered` or `RecordedRefused`). */
@Composable
internal fun CoreTaskAnswerSettlementEffect(
    controller: CoreTasksController,
    taskId: TaskID,
) {
    val feedback = LocalAppFeedback.current
    val deliveredToast = stringResource(persona.core.designsystem.R.string.designsystem_recorded_answer_delivered)
    val deliveredChoiceTemplate = stringResource(persona.core.designsystem.R.string.designsystem_recorded_answer_delivered_choice)
    val refusedToast = stringResource(persona.core.designsystem.R.string.designsystem_recorded_answer_refused)
    val refusedChoiceTemplate = stringResource(persona.core.designsystem.R.string.designsystem_recorded_answer_refused_choice)
    LaunchedEffect(controller, taskId) {
        controller.answerDeliverySettlements.collect { settled ->
            if (settled.todoId != taskId.raw) return@collect
            val choice = settled.chosen?.trim()?.takeIf(String::isNotEmpty)
            when (settled.status) {
                TodoAnswerDeliveryStatus.Delivered -> {
                    val text = if (choice != null) String.format(deliveredChoiceTemplate, choice) else deliveredToast
                    feedback?.notice(text, FeedbackStyle.Success)
                }
                TodoAnswerDeliveryStatus.RecordedRefused -> {
                    val text = if (choice != null) String.format(refusedChoiceTemplate, choice) else refusedToast
                    feedback?.notice(text, FeedbackStyle.Info)
                }
                else -> Unit
            }
        }
    }
}

/**
 * Displays a tracked recorded-answer delivery status card when the open ask has left `detail.ask`
 * (e.g. `delivered: "pending"` waiting for `todo_send_state` settlement, or settled `Delivered` / `RecordedRefused`).
 */
@Composable
internal fun CoreTaskRecordedDeliveryCard(
    address: TaskAddress,
    controller: CoreTasksController,
    record: TodoAnswerDeliveryRecord,
    agents: List<TodoAgent>,
    canWrite: Boolean,
    busy: Boolean,
    acceptedToast: String,
    fallbackError: String,
    onActionError: (String?) -> Unit,
    onOpenTerminal: ((SessionKey) -> Unit)?,
) {
    val scope = rememberCoroutineScope()
    val feedback = LocalAppFeedback.current
    val pendingToast = stringResource(persona.core.designsystem.R.string.designsystem_recorded_answer_pending)
    val supervisorToast = stringResource(persona.core.designsystem.R.string.designsystem_recorded_answer_supervisor)
    val refusedToast = stringResource(persona.core.designsystem.R.string.designsystem_recorded_answer_refused)
    val terminalTarget = record.terminal
        ?: agents.firstOrNull { it.releasedAt.isNullOrBlank() && it.dismissedAt.isNullOrBlank() }?.key
    val round = record.round.trim()
    val chosen = record.chosen?.trim()?.takeIf(String::isNotEmpty)
    val canResend = canWrite &&
        record.status == TodoAnswerDeliveryStatus.RecordedRefused &&
        controller.canResendRecordedDelivery(address.id, round)
    JCard(
        status = if (record.status == TodoAnswerDeliveryStatus.RecordedRefused) Status.NeedsYou else null,
        modifier = Modifier.fillMaxWidth().testTag("core-detail-recorded-delivery-card"),
    ) {
        RecordedAnswerDeliveryBanner(
            status = record.status,
            chosen = chosen,
            dialog = record.dialog,
            reason = record.reason,
            enabled = canWrite && !busy,
            sendingAgain = busy,
            onSendAgain = if (canResend) {
                {
                    onActionError(null)
                    scope.launch {
                        val result = controller.resendRecordedDelivery(address, round) ?: return@launch
                        result.onSuccess { delivery ->
                            when (delivery) {
                                TaskAnswerDelivery.Pending -> feedback?.notice(pendingToast, FeedbackStyle.Info)
                                TaskAnswerDelivery.RecordedForSupervisor -> feedback?.notice(supervisorToast, FeedbackStyle.Info)
                                TaskAnswerDelivery.RecordedRefused -> feedback?.notice(refusedToast, FeedbackStyle.Info)
                                TaskAnswerDelivery.Delivered -> feedback?.notice(acceptedToast, FeedbackStyle.Success)
                            }
                        }.onFailure { err ->
                            if (!isRecordedDeliveryRefusal(err)) {
                                onActionError(err.message?.takeIf(String::isNotBlank) ?: fallbackError)
                            }
                        }
                    }
                }
            } else null,
            onOpenTerminal = if (terminalTarget != null && onOpenTerminal != null) {
                { onOpenTerminal(terminalTarget) }
            } else null,
            testTagPrefix = "core-detail-delivery",
        )
    }
}

/**
 * Interactive pending ask card supporting options, quick responses, free-text reply, explicit decline,
 * and decide-later dismissal.
 */
@OptIn(ExperimentalLayoutApi::class)
@Composable
internal fun CoreTaskAskCard(
    ask: TodoAsk,
    canWrite: Boolean,
    canDismiss: Boolean,
    busy: Boolean,
    onAccept: (CoreTaskAccept) -> Unit,
    onAnswerAsk: (String, TodoAskAnswer) -> Unit,
    onAnswerAskText: suspend (String, String) -> Boolean,
    onDismissDecision: () -> Unit,
    onOpenTerminal: (() -> Unit)? = null,
    onResendRecorded: (() -> Unit)? = null,
    blockedDialog: String? = null,
    blockedReason: String? = null,
    deliveryRecord: TodoAnswerDeliveryRecord? = null,
    hasLocalRefusal: Boolean = false,
) {
    val askedAt = ask.askedAt.takeIf(String::isNotBlank) ?: return
    val decisionAskId = CoreTaskDetailFormat.decisionAskId(ask)
    val isDecisionAsk = ask.outcome == "decide" && decisionAskId != null
    val blockedChoice = ask.blockedChoice ?: deliveryRecord?.takeIf { it.status == TodoAnswerDeliveryStatus.RecordedRefused }?.chosen
    val isBlockedOrRefused = blockedChoice != null || hasLocalRefusal || deliveryRecord?.status == TodoAnswerDeliveryStatus.RecordedRefused
    val isPendingOrSettled = deliveryRecord != null && deliveryRecord.status != TodoAnswerDeliveryStatus.RecordedRefused
    val prompt = ask.headline?.takeIf(String::isNotBlank)
        ?: ask.question?.takeIf(String::isNotBlank)
        ?: ask.verdict.takeIf(String::isNotBlank)
        ?: ask.summary?.takeIf(String::isNotBlank)
        ?: stringResource(R.string.agents_tasks_kernel_waiting_on_you)
    var replyText by remember(askedAt) { mutableStateOf("") }
    var sendingReply by remember(askedAt) { mutableStateOf(false) }
    var blockedAction by remember(askedAt) { mutableStateOf<CoreTaskBlockedAction?>(null) }
    val executionOverrides = remember(askedAt, ask.options?.map { it.executionPermission?.revision }) {
        mutableStateMapOf<Int, String>()
    }
    LaunchedEffect(busy) { if (!busy) blockedAction = null }
    val scope = rememberCoroutineScope()

    JCard(status = Status.NeedsYou, modifier = Modifier.fillMaxWidth().testTag("core-detail-ask-card")) {
        Column(verticalArrangement = Arrangement.spacedBy(Tokens.Space.s)) {
            Text(
                text = stringResource(R.string.agents_tasks_kernel_waiting_on_you),
                style = PersonaTheme.type.caption,
                color = PersonaTheme.palette.status(Status.NeedsYou).text,
            )
            Text(text = prompt, style = PersonaTheme.type.bodyStrong, color = PersonaTheme.palette.ink)
            ask.detail?.takeIf(String::isNotBlank)?.let { detail ->
                Text(text = detail, style = PersonaTheme.type.callout, color = PersonaTheme.palette.ink2)
            }
            if (isPendingOrSettled && deliveryRecord != null) {
                RecordedAnswerDeliveryBanner(
                    status = deliveryRecord.status,
                    chosen = deliveryRecord.chosen,
                    testTagPrefix = "core-detail-ask-delivery",
                )
            } else if (isBlockedOrRefused) {
                val chosenValue = blockedChoice.orEmpty()
                val matchesOption = chosenValue.isNotBlank() &&
                    ask.options.orEmpty().any { it.label == chosenValue }
                BlockedRoundSection(
                    chosen = chosenValue,
                    dialog = blockedDialog,
                    reason = blockedReason,
                    enabled = canWrite && !busy,
                    sendingAgain = busy && blockedAction == CoreTaskBlockedAction.Resending,
                    declining = busy && blockedAction == CoreTaskBlockedAction.Declining,
                    onSendAgain = if (canWrite) {
                        {
                            blockedAction = CoreTaskBlockedAction.Resending
                            if (onResendRecorded != null) {
                                onResendRecorded()
                            } else if (isDecisionAsk && decisionAskId != null && chosenValue.isNotBlank()) {
                                val answer = if (matchesOption || ask.options.isNullOrEmpty()) {
                                    TodoAskAnswer(option = chosenValue)
                                } else {
                                    TodoAskAnswer(text = chosenValue)
                                }
                                onAnswerAsk(decisionAskId, answer)
                            } else {
                                onAccept(CoreTaskAccept(askedAt = askedAt, option = chosenValue.takeIf(String::isNotBlank)))
                            }
                        }
                    } else null,
                    onOpenTerminal = onOpenTerminal,
                    onDontHandle = if (canWrite && decisionAskId != null) {
                        {
                            blockedAction = CoreTaskBlockedAction.Declining
                            onAnswerAsk(decisionAskId, TodoAskAnswer(outcome = TodoAskAnswerOutcome.DECLINE))
                        }
                    } else null,
                    testTagPrefix = "core-detail-ask-blocked",
                )
            } else if (canWrite) {
                val options = ask.options.orEmpty()
                val executionChoices = options.mapIndexed { idx, opt ->
                    opt.executionPermission?.let { ep ->
                        ExecutionPermissionChoice(
                            effectiveMode = ep.mode,
                            source = ep.source,
                            roleLabel = ep.roleLabel?.takeIf(String::isNotBlank) ?: ep.roleHandle?.takeIf(String::isNotBlank),
                            runtimeLine = formatExecutionRuntimeLine(ep.machine, ep.host, ep.agent, ep.launcher),
                            workspace = ep.workspace?.takeIf(String::isNotBlank),
                            allowedModes = ep.allowedModes,
                            reason = ep.reason,
                            overrideMode = executionOverrides[idx],
                            revision = ep.revision,
                        )
                    }
                }
                executionChoices.forEachIndexed { idx, exec ->
                    if (exec != null) {
                        ExecutionPermissionBox(
                            choice = exec,
                            enabled = !busy && !sendingReply,
                            onSelectMode = { mode ->
                                if (mode.isNullOrBlank()) executionOverrides.remove(idx)
                                else executionOverrides[idx] = mode
                            },
                            testTagPrefix = "core-detail-exec-perm-$idx",
                        )
                    }
                }
                FlowRow(
                    horizontalArrangement = Arrangement.spacedBy(Tokens.Space.s),
                    verticalArrangement = Arrangement.spacedBy(Tokens.Space.s),
                ) {
                    if (options.isNotEmpty()) {
                        options.forEachIndexed { idx, opt ->
                            val isRecommended = !ask.recommend.isNullOrBlank() && opt.label == ask.recommend
                            val primary = if (ask.recommend.isNullOrBlank()) idx == 0 else isRecommended
                            val exec = executionChoices.getOrNull(idx)
                            JButton(
                                text = opt.label,
                                onClick = {
                                    if (isDecisionAsk && decisionAskId != null) {
                                        onAnswerAsk(
                                            decisionAskId,
                                            TodoAskAnswer(
                                                option = opt.label,
                                                executionMode = exec?.selectedMode,
                                                executionRevision = exec?.revision,
                                            ),
                                        )
                                    } else {
                                        onAccept(
                                            CoreTaskAccept(
                                                askedAt = askedAt,
                                                option = opt.id?.raw ?: opt.label,
                                                executionMode = exec?.selectedMode,
                                                executionRevision = exec?.revision,
                                            ),
                                        )
                                    }
                                },
                                kind = if (primary) JButtonKind.Primary else JButtonKind.Secondary,
                                size = JButtonSize.Small,
                                enabled = !busy && !sendingReply && exec?.isBlocked != true,
                                modifier = Modifier.testTag("core-detail-ask-option-$idx"),
                            )
                        }
                    } else {
                        JButton(
                            text = stringResource(R.string.agents_tasks_kernel_accept_action),
                            onClick = { onAccept(CoreTaskAccept(askedAt = askedAt)) },
                            kind = JButtonKind.Primary,
                            size = JButtonSize.Small,
                            enabled = !busy && !sendingReply,
                            modifier = Modifier.testTag("core-detail-accept"),
                        )
                    }
                }
                FlowRow(
                    horizontalArrangement = Arrangement.spacedBy(Tokens.Space.s),
                    verticalArrangement = Arrangement.spacedBy(Tokens.Space.xs),
                ) {
                    JButton(
                        text = stringResource(R.string.agents_tasks_kernel_accept_decide_yourself),
                        onClick = {
                            if (isDecisionAsk && decisionAskId != null) {
                                onAnswerAsk(decisionAskId, TodoAskAnswer(response = "decide_yourself"))
                            } else {
                                onAccept(CoreTaskAccept(askedAt = askedAt, response = CoreTaskAccept.Response.DecideYourself))
                            }
                        },
                        kind = JButtonKind.Quiet,
                        size = JButtonSize.Small,
                        enabled = !busy && !sendingReply,
                        modifier = Modifier.testTag("core-detail-ask-decide-yourself"),
                    )
                    JButton(
                        text = stringResource(R.string.agents_tasks_kernel_accept_explain_first),
                        onClick = {
                            if (isDecisionAsk && decisionAskId != null) {
                                onAnswerAsk(decisionAskId, TodoAskAnswer(response = "explain_first"))
                            } else {
                                onAccept(CoreTaskAccept(askedAt = askedAt, response = CoreTaskAccept.Response.ExplainFirst))
                            }
                        },
                        kind = JButtonKind.Quiet,
                        size = JButtonSize.Small,
                        enabled = !busy && !sendingReply,
                        modifier = Modifier.testTag("core-detail-ask-explain-first"),
                    )
                    JButton(
                        text = stringResource(R.string.agents_tasks_kernel_ask_not_what_i_asked),
                        onClick = {
                            if (isDecisionAsk && decisionAskId != null) {
                                onAnswerAsk(decisionAskId, TodoAskAnswer(response = "not_what_i_asked"))
                            } else {
                                onAccept(CoreTaskAccept(askedAt = askedAt, response = CoreTaskAccept.Response.NotWhatIAsked))
                            }
                        },
                        kind = JButtonKind.Quiet,
                        size = JButtonSize.Small,
                        enabled = !busy && !sendingReply,
                        modifier = Modifier.testTag("core-detail-ask-not-what-i-asked"),
                    )
                    if (isDecisionAsk && decisionAskId != null) {
                        JButton(
                            text = stringResource(R.string.agents_tasks_kernel_ask_decline),
                            onClick = {
                                onAnswerAsk(decisionAskId, TodoAskAnswer(outcome = TodoAskAnswerOutcome.DECLINE))
                            },
                            kind = JButtonKind.Quiet,
                            size = JButtonSize.Small,
                            enabled = !busy && !sendingReply,
                            modifier = Modifier.testTag("core-detail-ask-decline"),
                        )
                        if (canDismiss) {
                            JButton(
                                text = stringResource(R.string.agents_tasks_kernel_ask_decide_later),
                                onClick = onDismissDecision,
                                kind = JButtonKind.Quiet,
                                size = JButtonSize.Small,
                                enabled = !busy && !sendingReply,
                                modifier = Modifier.testTag("core-detail-ask-dismiss"),
                            )
                        }
                    }
                }
                if (isDecisionAsk && decisionAskId != null) {
                    JTextField(
                        value = replyText,
                        onValueChange = { replyText = it },
                        placeholder = stringResource(R.string.agents_tasks_kernel_ask_reply_placeholder),
                        minLines = 1,
                        maxLines = 4,
                        enabled = !busy && !sendingReply,
                        modifier = Modifier.fillMaxWidth().testTag("core-detail-ask-reply-input"),
                    )
                    Row(
                        modifier = Modifier.fillMaxWidth(),
                        horizontalArrangement = Arrangement.End,
                    ) {
                        JButton(
                            text = stringResource(R.string.agents_tasks_kernel_ask_send),
                            onClick = {
                                val trimmed = replyText.trim()
                                if (trimmed.isEmpty() || busy || sendingReply) return@JButton
                                sendingReply = true
                                scope.launch {
                                    val sent = try {
                                        onAnswerAskText(decisionAskId, trimmed)
                                    } finally {
                                        sendingReply = false
                                    }
                                    if (sent) replyText = ""
                                }
                            },
                            kind = JButtonKind.Primary,
                            size = JButtonSize.Small,
                            icon = PersonaIcons.send,
                            enabled = replyText.isNotBlank() && !busy && !sendingReply,
                            loading = sendingReply,
                            modifier = Modifier.testTag("core-detail-ask-reply-send"),
                        )
                    }
                }
            }
        }
    }
}

/** Compact card shown when the pending decision review has been dismissed, with an inline Undo action. */
@Composable
internal fun CoreTaskAskDismissedCard(
    canWrite: Boolean,
    busy: Boolean,
    onUndoDismiss: () -> Unit,
) {
    JCard(modifier = Modifier.fillMaxWidth().testTag("core-detail-ask-dismissed-card")) {
        Row(
            modifier = Modifier.fillMaxWidth(),
            verticalAlignment = Alignment.CenterVertically,
            horizontalArrangement = Arrangement.spacedBy(Tokens.Space.s),
        ) {
            JIcon(PersonaIcons.time, contentDescription = null, tint = PersonaTheme.palette.ink2)
            Text(
                text = stringResource(R.string.agents_tasks_kernel_ask_dismissed_label),
                style = PersonaTheme.type.body,
                color = PersonaTheme.palette.ink2,
                modifier = Modifier.weight(1f),
            )
            if (canWrite) {
                JButton(
                    text = stringResource(R.string.agents_tasks_kernel_ask_undo_dismiss),
                    onClick = onUndoDismiss,
                    kind = JButtonKind.Secondary,
                    size = JButtonSize.Small,
                    icon = PersonaIcons.undo,
                    enabled = !busy,
                    modifier = Modifier.testTag("core-detail-ask-undo-dismiss"),
                )
            }
        }
    }
}

/** Sheet to record a new decision or revise an existing decision (`supersedes_id`). */
@Composable
internal fun CoreTaskDecisionSheet(
    address: TaskAddress,
    form: CoreTaskDecisionForm,
    controller: CoreTasksController,
    onDismiss: () -> Unit,
    onSaved: (revised: Boolean) -> Unit,
) {
    val supersedes = form.supersedes
    var question by remember(supersedes?.id) { mutableStateOf(supersedes?.question.orEmpty()) }
    var choice by remember(supersedes?.id) { mutableStateOf("") }
    var reason by remember(supersedes?.id) { mutableStateOf("") }
    var saving by remember { mutableStateOf(false) }
    var errorText by remember { mutableStateOf<String?>(null) }
    var askDiscard by remember { mutableStateOf(false) }
    val scope = rememberCoroutineScope()
    val fallbackError = stringResource(R.string.agents_tasks_kernel_action_failed)
    val ready = question.isNotBlank() && choice.isNotBlank()
    val unsaved = choice.isNotBlank() || reason.isNotBlank() || question != supersedes?.question.orEmpty()

    if (askDiscard) {
        JDialog(
            onDismiss = { askDiscard = false },
            title = stringResource(R.string.agents_tasks_kernel_discard_title),
            text = stringResource(R.string.agents_tasks_kernel_discard_body),
            destructive = true,
            confirm = stringResource(R.string.agents_tasks_kernel_discard_action) to {
                askDiscard = false
                onDismiss()
            },
            dismiss = stringResource(R.string.agents_tasks_kernel_keep_editing) to { askDiscard = false },
        )
    }

    JSheet(
        onDismiss = onDismiss,
        title = stringResource(
            if (supersedes == null) R.string.agents_tasks_kernel_decision_add_title
            else R.string.agents_tasks_kernel_decision_revise_title,
        ),
        dismissible = !saving && !unsaved,
        onBlockedDismiss = { if (!saving) askDiscard = true },
        scrollable = true,
    ) {
        Column(
            modifier = Modifier.fillMaxWidth().imePadding(),
            verticalArrangement = Arrangement.spacedBy(Tokens.Space.m),
        ) {
            errorText?.let { JNotice(text = it, status = Status.NeedsYou, icon = PersonaIcons.error) }
            if (supersedes != null && supersedes.choice.isNotBlank()) {
                JInlineStatus(
                    text = stringResource(R.string.agents_tasks_kernel_decision_revises, supersedes.choice),
                    tone = InlineTone.Caution,
                    icon = PersonaIcons.edit,
                    modifier = Modifier.testTag("core-decision-supersedes-note"),
                )
            }
            JTextField(
                value = question,
                onValueChange = { question = it },
                label = stringResource(R.string.agents_tasks_kernel_decision_question_label),
                placeholder = stringResource(R.string.agents_tasks_kernel_decision_question_placeholder),
                maxLines = 3,
                enabled = !saving,
                modifier = Modifier.fillMaxWidth().testTag("core-decision-question-input"),
            )
            JTextField(
                value = choice,
                onValueChange = { choice = it },
                label = stringResource(R.string.agents_tasks_kernel_decision_choice_label),
                placeholder = stringResource(R.string.agents_tasks_kernel_decision_choice_placeholder),
                maxLines = 4,
                enabled = !saving,
                modifier = Modifier.fillMaxWidth().testTag("core-decision-choice-input"),
            )
            JTextField(
                value = reason,
                onValueChange = { reason = it },
                label = stringResource(R.string.agents_tasks_kernel_decision_reason_label),
                placeholder = stringResource(R.string.agents_tasks_kernel_decision_reason_placeholder),
                minLines = 2,
                maxLines = 5,
                enabled = !saving,
                modifier = Modifier.fillMaxWidth().testTag("core-decision-reason-input"),
            )
            Row(
                modifier = Modifier.fillMaxWidth(),
                horizontalArrangement = Arrangement.spacedBy(Tokens.Space.s, Alignment.End),
            ) {
                JButton(
                    text = stringResource(persona.core.designsystem.R.string.designsystem_cancel),
                    onClick = { if (unsaved) askDiscard = true else onDismiss() },
                    kind = JButtonKind.Quiet,
                    size = JButtonSize.Medium,
                    enabled = !saving,
                )
                JButton(
                    text = stringResource(
                        if (supersedes == null) R.string.agents_tasks_kernel_decision_save_action
                        else R.string.agents_tasks_kernel_decision_revise_action,
                    ),
                    onClick = {
                        if (!ready || saving) return@JButton
                        saving = true
                        errorText = null
                        scope.launch {
                            val result = controller.recordDecision(
                                address,
                                CoreTaskDecisionInput(
                                    question = question.trim(),
                                    choice = choice.trim(),
                                    reason = reason.trim().takeIf(String::isNotEmpty),
                                    supersedesId = supersedes?.id,
                                ),
                            )
                            saving = false
                            result.onSuccess { onSaved(supersedes != null) }.onFailure { error ->
                                errorText = error.message?.takeIf(String::isNotBlank) ?: fallbackError
                            }
                        }
                    },
                    kind = JButtonKind.Primary,
                    size = JButtonSize.Medium,
                    enabled = ready && !saving,
                    loading = saving,
                    modifier = Modifier.testTag("core-decision-save"),
                )
            }
        }
    }
}

/** Task links section (`links`), with safe link opening, Add link button, and per-link removal. */
internal fun LazyListScope.coreTaskLinksSection(
    links: List<CoreTaskLink>,
    canWrite: Boolean,
    busy: Boolean,
    onOpenLink: (String) -> Unit,
    onAddLink: () -> Unit,
    onRemoveLink: (CoreTaskLink) -> Unit,
) {
    if (links.isEmpty()) return
    item(key = "core-detail-links-header") {
        JSectionHeader(
            title = stringResource(R.string.agents_tasks_kernel_links_title),
            count = links.size,
            action = if (canWrite) ({
                JTextButton(
                    text = stringResource(R.string.agents_tasks_kernel_link_add),
                    onClick = onAddLink,
                    enabled = !busy,
                    icon = PersonaIcons.add,
                    modifier = Modifier.testTag("core-detail-link-add"),
                )
            }) else null,
            modifier = Modifier.testTag("core-detail-links-header"),
        )
    }
    links.forEachIndexed { index, link ->
        val key = link.id.takeIf(String::isNotBlank) ?: index.toString()
        item(key = "core-detail-link-$index-$key") {
            JGroupItem(GroupPosition.of(index, links.size)) {
                CoreTaskLinkRow(
                    link = link,
                    index = index,
                    canRemove = canWrite && !CoreTaskDetailFormat.isManagedLink(link),
                    busy = busy,
                    onOpenLink = onOpenLink,
                    onRemove = { onRemoveLink(link) },
                )
            }
        }
    }
}

@OptIn(ExperimentalLayoutApi::class)
@Composable
private fun CoreTaskLinkRow(
    link: CoreTaskLink,
    index: Int,
    canRemove: Boolean,
    busy: Boolean,
    onOpenLink: (String) -> Unit,
    onRemove: () -> Unit,
) {
    val palette = PersonaTheme.palette
    val safeUrl = CoreTaskDetailFormat.safeExternalUrl(link.url)
    val primary = CoreTaskDetailFormat.linkPrimaryText(link)
    val kindLabel = CoreTaskDetailFormat.linkKindLabelRes(link.kind)?.let { stringResource(it) } ?: link.kind
    val roleLabel = stringResource(CoreTaskDetailFormat.linkRoleLabelRes(link.role))
    val secondary = link.externalRef?.trim()?.takeIf { it.isNotEmpty() && it != primary }
        ?: safeUrl?.takeIf { it != primary }

    JRow(
        onClick = safeUrl?.let { url -> { onOpenLink(url) } },
        chevron = safeUrl != null && !canRemove,
        modifier = Modifier.testTag("core-detail-link-row-$index"),
        trailing = if (canRemove) ({
            JIconButton(
                icon = PersonaIcons.delete,
                contentDescription = stringResource(R.string.agents_tasks_kernel_link_remove_action),
                onClick = onRemove,
                enabled = !busy,
                raised = false,
                modifier = Modifier.testTag("core-detail-link-remove-${link.id}"),
            )
        }) else null,
    ) {
        JIcon(
            icon = CoreTaskDetailFormat.linkIcon(link.kind),
            contentDescription = null,
            tint = if (safeUrl != null) palette.link else palette.ink2,
        )
        Spacer(Modifier.width(Tokens.Space.m))
        Column(
            modifier = Modifier.weight(1f),
            verticalArrangement = Arrangement.spacedBy(Tokens.Space.xs),
        ) {
            Text(
                text = primary,
                style = PersonaTheme.type.body,
                color = if (safeUrl != null) palette.link else palette.ink,
                maxLines = 2,
                overflow = TextOverflow.Ellipsis,
            )
            FlowRow(
                horizontalArrangement = Arrangement.spacedBy(Tokens.Space.xs),
                verticalArrangement = Arrangement.spacedBy(Tokens.Space.xs),
            ) {
                if (kindLabel.isNotBlank()) JTag(text = kindLabel)
                JTag(
                    text = roleLabel,
                    tone = if (link.role.equals("delivery", ignoreCase = true)) Tone.Positive else Tone.Neutral,
                )
                link.deliveryState?.trim()?.takeIf(String::isNotEmpty)?.let { state ->
                    JTag(text = state)
                }
            }
            if (secondary != null) {
                Text(
                    text = secondary,
                    style = PersonaTheme.type.caption,
                    color = palette.ink3,
                    maxLines = 1,
                    overflow = TextOverflow.Ellipsis,
                )
            }
        }
    }
}

/** Sheet to add a task link with HTTP(S) URL auto-detection, optional label, and role selection. */
@Composable
internal fun CoreTaskAddLinkSheet(
    address: TaskAddress,
    controller: CoreTasksController,
    onDismiss: () -> Unit,
    onAdded: () -> Unit,
) {
    var urlText by remember { mutableStateOf("") }
    var labelText by remember { mutableStateOf("") }
    var role by remember { mutableStateOf(CoreTaskLinkRole.Reference) }
    var roleTouched by remember { mutableStateOf(false) }
    var saving by remember { mutableStateOf(false) }
    var errorText by remember { mutableStateOf<String?>(null) }
    var askDiscard by remember { mutableStateOf(false) }
    val scope = rememberCoroutineScope()
    val fallbackError = stringResource(R.string.agents_tasks_kernel_action_failed)
    val parsed = remember(urlText) { CoreTaskDetailFormat.parseTaskLinkUrl(urlText) }
    val unsaved = urlText.isNotBlank() || labelText.isNotBlank()
    val roles = remember { listOf(CoreTaskLinkRole.Reference, CoreTaskLinkRole.Delivery, CoreTaskLinkRole.Context) }

    if (askDiscard) {
        JDialog(
            onDismiss = { askDiscard = false },
            title = stringResource(R.string.agents_tasks_kernel_discard_title),
            text = stringResource(R.string.agents_tasks_kernel_discard_body),
            destructive = true,
            confirm = stringResource(R.string.agents_tasks_kernel_discard_action) to {
                askDiscard = false
                onDismiss()
            },
            dismiss = stringResource(R.string.agents_tasks_kernel_keep_editing) to { askDiscard = false },
        )
    }

    JSheet(
        onDismiss = onDismiss,
        title = stringResource(R.string.agents_tasks_kernel_link_add_title),
        dismissible = !saving && !unsaved,
        onBlockedDismiss = { if (!saving) askDiscard = true },
        scrollable = true,
    ) {
        Column(
            modifier = Modifier.fillMaxWidth().imePadding(),
            verticalArrangement = Arrangement.spacedBy(Tokens.Space.m),
        ) {
            errorText?.let { JNotice(text = it, status = Status.NeedsYou, icon = PersonaIcons.error) }
            JTextField(
                value = urlText,
                onValueChange = { next ->
                    urlText = next
                    errorText = null
                    val nextParsed = CoreTaskDetailFormat.parseTaskLinkUrl(next)
                    if (nextParsed != null && !roleTouched) {
                        role = nextParsed.role
                    }
                },
                label = stringResource(R.string.agents_tasks_kernel_link_url_label),
                placeholder = stringResource(R.string.agents_tasks_kernel_link_url_placeholder),
                singleLine = true,
                enabled = !saving,
                modifier = Modifier.fillMaxWidth().testTag("core-link-url-input"),
            )
            if (parsed != null) {
                val detectedKind = CoreTaskDetailFormat.linkKindLabelRes(parsed.kind)?.let { stringResource(it) } ?: parsed.kind
                JInlineStatus(
                    text = stringResource(R.string.agents_tasks_kernel_link_detected, detectedKind, parsed.externalRef),
                    tone = InlineTone.Done,
                    icon = CoreTaskDetailFormat.linkIcon(parsed.kind),
                    modifier = Modifier.testTag("core-link-detected-status"),
                )
            } else if (urlText.isNotBlank()) {
                JInlineStatus(
                    text = stringResource(R.string.agents_tasks_kernel_link_url_invalid),
                    tone = InlineTone.Failed,
                    icon = PersonaIcons.error,
                    modifier = Modifier.testTag("core-link-invalid-status"),
                )
            }
            JTextField(
                value = labelText,
                onValueChange = { labelText = it },
                label = stringResource(R.string.agents_tasks_kernel_link_label_field),
                placeholder = stringResource(R.string.agents_tasks_kernel_link_label_placeholder),
                singleLine = true,
                enabled = !saving,
                modifier = Modifier.fillMaxWidth().testTag("core-link-label-input"),
            )
            JSegmented(
                options = listOf(
                    JSegment(stringResource(R.string.agents_tasks_kernel_link_role_reference)),
                    JSegment(stringResource(R.string.agents_tasks_kernel_link_role_delivery)),
                    JSegment(stringResource(R.string.agents_tasks_kernel_link_role_context)),
                ),
                selected = roles.indexOf(role).coerceAtLeast(0),
                onSelect = { idx ->
                    role = roles[idx]
                    roleTouched = true
                },
                compact = true,
                modifier = Modifier.fillMaxWidth().testTag("core-link-role-strip"),
            )
            Row(
                modifier = Modifier.fillMaxWidth(),
                horizontalArrangement = Arrangement.spacedBy(Tokens.Space.s, Alignment.End),
            ) {
                JButton(
                    text = stringResource(persona.core.designsystem.R.string.designsystem_cancel),
                    onClick = { if (unsaved) askDiscard = true else onDismiss() },
                    kind = JButtonKind.Quiet,
                    size = JButtonSize.Medium,
                    enabled = !saving,
                )
                JButton(
                    text = stringResource(R.string.agents_tasks_kernel_add_action),
                    onClick = {
                        val current = parsed ?: return@JButton
                        if (saving) return@JButton
                        saving = true
                        errorText = null
                        scope.launch {
                            val result = controller.addLink(
                                address,
                                CoreTaskLinkInput(
                                    kind = current.kind,
                                    externalRef = current.externalRef,
                                    role = role,
                                    label = labelText.trim().takeIf(String::isNotEmpty),
                                    url = current.url,
                                ),
                            )
                            saving = false
                            result.onSuccess { onAdded() }.onFailure { error ->
                                errorText = error.message?.takeIf(String::isNotBlank) ?: fallbackError
                            }
                        }
                    },
                    kind = JButtonKind.Primary,
                    size = JButtonSize.Medium,
                    enabled = parsed != null && !saving,
                    loading = saving,
                    modifier = Modifier.testTag("core-link-save"),
                )
            }
        }
    }
}

/** Modal sheets and confirmation dialogs owned by [CoreTaskDetailScreen]. */
@Composable
internal fun CoreTaskDetailOverlays(
    address: TaskAddress,
    detail: CoreTaskDetail?,
    controller: CoreTasksController,
    busy: Boolean,
    machines: List<Machine>,
    sessions: List<Session>,
    loadLaunchers: (suspend (String) -> List<AgentLauncher>)?,
    overlays: CoreTaskDetailOverlayState,
    onActionError: (String) -> Unit,
    onDeleted: () -> Unit,
) {
    val scope = rememberCoroutineScope()
    val feedback = LocalAppFeedback.current
    val fallbackError = stringResource(R.string.agents_tasks_kernel_action_failed)
    val savedToast = stringResource(R.string.agents_tasks_kernel_saved_toast)
    val blockerAddedToast = stringResource(R.string.agents_tasks_kernel_blocker_added_toast)
    val deletedToast = stringResource(R.string.agents_tasks_kernel_deleted_toast)
    val decisionSavedToast = stringResource(R.string.agents_tasks_kernel_decision_saved_toast)
    val decisionRevisedToast = stringResource(R.string.agents_tasks_kernel_decision_revised_toast)
    val decisionUnlinkedToast = stringResource(R.string.agents_tasks_kernel_decision_unlinked_toast)
    val linkAddedToast = stringResource(R.string.agents_tasks_kernel_link_added_toast)
    val linkRemovedToast = stringResource(R.string.agents_tasks_kernel_link_removed_toast)
    val handoverDeliveredToast = stringResource(R.string.agents_tasks_kernel_hand_over_delivered_toast)
    val handoverPendingToast = stringResource(R.string.agents_tasks_kernel_hand_over_pending_toast)
    val handoverUnknownToast = stringResource(R.string.agents_tasks_kernel_hand_over_unknown_toast)
    val handoverRejectedToast = stringResource(R.string.agents_tasks_kernel_hand_over_rejected_toast)
    val handoverRecordedToast = stringResource(R.string.agents_tasks_kernel_hand_over_recorded_toast)
    val agentLinkedToast = stringResource(R.string.agents_tasks_kernel_agent_linked_toast)
    val agentUnlinkedToast = stringResource(R.string.agents_tasks_kernel_agent_unlinked_toast)

    if (overlays.editOpen && detail != null) {
        CoreTaskEditSheet(
            address = address,
            detail = detail,
            controller = controller,
            onDismiss = { overlays.editOpen = false },
            onSaved = {
                overlays.editOpen = false
                feedback?.notice(savedToast, FeedbackStyle.Success)
            },
        )
    }
    if (overlays.addBlockerOpen && detail != null) {
        val excluding = remember(address, detail.gates, detail.blocks) {
            buildSet {
                add(address.id)
                detail.gates.filter { it.state == CoreTaskGate.State.Active && it.kind == CoreTaskGate.Kind.TaskDone }
                    .forEach { add(TaskID(it.target)) }
                detail.blocks.forEach { add(it.id) }
            }
        }
        CoreTaskAddBlockerSheet(
            address = address,
            controller = controller,
            excluding = excluding,
            onDismiss = { overlays.addBlockerOpen = false },
            onAdded = {
                overlays.addBlockerOpen = false
                feedback?.notice(blockerAddedToast, FeedbackStyle.Success)
            },
        )
    }
    overlays.decisionForm?.takeIf { detail != null }?.let { form ->
        CoreTaskDecisionSheet(
            address = address,
            form = form,
            controller = controller,
            onDismiss = { overlays.decisionForm = null },
            onSaved = { revised ->
                overlays.decisionForm = null
                feedback?.notice(if (revised) decisionRevisedToast else decisionSavedToast, FeedbackStyle.Success)
            },
        )
    }
    overlays.unlinkDecisionTarget?.let { target ->
        JDialog(
            onDismiss = { if (!busy) overlays.unlinkDecisionTarget = null },
            title = stringResource(R.string.agents_tasks_kernel_decision_unlink_title),
            text = stringResource(R.string.agents_tasks_kernel_decision_unlink_body),
            confirmLoading = busy,
            confirm = stringResource(R.string.agents_tasks_kernel_decision_unlink_confirm) to {
                scope.launch {
                    val result = controller.editDecisionSupersedes(address, target.id, "")
                    overlays.unlinkDecisionTarget = null
                    result.onSuccess {
                        feedback?.notice(decisionUnlinkedToast, FeedbackStyle.Success)
                    }.onFailure { error ->
                        onActionError(error.message?.takeIf(String::isNotBlank) ?: fallbackError)
                    }
                }
            },
        )
    }
    if (overlays.addLinkOpen && detail != null) {
        CoreTaskAddLinkSheet(
            address = address,
            controller = controller,
            onDismiss = { overlays.addLinkOpen = false },
            onAdded = {
                overlays.addLinkOpen = false
                feedback?.notice(linkAddedToast, FeedbackStyle.Success)
            },
        )
    }
    overlays.removeLinkTarget?.let { target ->
        JDialog(
            onDismiss = { if (!busy) overlays.removeLinkTarget = null },
            title = stringResource(R.string.agents_tasks_kernel_link_remove_title),
            text = stringResource(
                R.string.agents_tasks_kernel_link_remove_body,
                CoreTaskDetailFormat.linkPrimaryText(target),
            ),
            destructive = true,
            confirmLoading = busy,
            confirm = stringResource(R.string.agents_tasks_kernel_link_remove_action) to {
                scope.launch {
                    val result = controller.removeLink(address, target.id)
                    overlays.removeLinkTarget = null
                    result.onSuccess {
                        feedback?.notice(linkRemovedToast, FeedbackStyle.Info)
                    }.onFailure { error ->
                        onActionError(error.message?.takeIf(String::isNotBlank) ?: fallbackError)
                    }
                }
            },
        )
    }
    if (overlays.handoverOpen && detail != null) {
        CoreTaskHandoverSheet(
            address = address,
            detail = detail,
            controller = controller,
            machines = machines,
            sessions = sessions,
            loadLaunchers = loadLaunchers,
            onDismiss = { overlays.handoverOpen = false },
            onHandedOver = { record ->
                overlays.handoverOpen = false
                val (message, style) = when (record.deliveryStatus) {
                    HandoffDeliveryStatus.Accepted -> handoverDeliveredToast to FeedbackStyle.Success
                    HandoffDeliveryStatus.Pending -> handoverPendingToast to FeedbackStyle.Info
                    HandoffDeliveryStatus.Unknown -> handoverUnknownToast to FeedbackStyle.Info
                    HandoffDeliveryStatus.Rejected -> handoverRejectedToast to FeedbackStyle.Info
                    null -> handoverRecordedToast to FeedbackStyle.Success
                }
                feedback?.notice(message, style)
            },
        )
    }
    if (overlays.linkAgentOpen && detail != null) {
        CoreTaskLinkAgentSheet(
            address = address,
            detail = detail,
            controller = controller,
            machines = machines,
            sessions = sessions,
            onDismiss = { overlays.linkAgentOpen = false },
            onLinked = {
                overlays.linkAgentOpen = false
                feedback?.notice(agentLinkedToast, FeedbackStyle.Success)
            },
        )
    }
    overlays.unlinkAgentTarget?.let { target ->
        CoreTaskUnlinkAgentDialog(
            agent = target,
            busy = busy,
            onDismiss = { overlays.unlinkAgentTarget = null },
            onConfirm = {
                scope.launch {
                    val result = controller.unbindAgent(address, target.machineId, target.sessionId)
                    overlays.unlinkAgentTarget = null
                    result.onSuccess {
                        feedback?.notice(agentUnlinkedToast, FeedbackStyle.Info)
                    }.onFailure { error ->
                        onActionError(error.message?.takeIf(String::isNotBlank) ?: fallbackError)
                    }
                }
            },
        )
    }
    if (overlays.deleteOpen) {
        JDialog(
            onDismiss = { if (!busy) overlays.deleteOpen = false },
            title = stringResource(R.string.agents_tasks_kernel_delete_title),
            text = stringResource(R.string.agents_tasks_kernel_delete_body),
            destructive = true,
            confirmLoading = busy,
            confirm = stringResource(R.string.agents_tasks_kernel_delete_action) to {
                scope.launch {
                    val result = controller.deleteTask(address)
                    result.onSuccess {
                        overlays.deleteOpen = false
                        feedback?.notice(deletedToast, FeedbackStyle.Info)
                        onDeleted()
                    }.onFailure { error ->
                        overlays.deleteOpen = false
                        onActionError(error.message?.takeIf(String::isNotBlank) ?: fallbackError)
                    }
                }
            },
        )
    }
}
