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
import androidx.compose.foundation.layout.defaultMinSize
import androidx.compose.foundation.layout.fillMaxWidth
import androidx.compose.foundation.layout.padding
import androidx.compose.foundation.lazy.LazyColumn
import androidx.compose.foundation.lazy.items
import androidx.compose.foundation.lazy.rememberLazyListState
import androidx.compose.foundation.shape.CircleShape
import androidx.compose.foundation.shape.RoundedCornerShape
import androidx.compose.foundation.text.BasicTextField
import androidx.compose.foundation.text.KeyboardActions
import androidx.compose.foundation.text.KeyboardOptions
import androidx.compose.runtime.Composable
import androidx.compose.runtime.LaunchedEffect
import androidx.compose.runtime.getValue
import androidx.compose.runtime.mutableStateOf
import androidx.compose.runtime.remember
import androidx.compose.runtime.saveable.rememberSaveable
import androidx.compose.runtime.setValue
import androidx.compose.ui.Alignment
import androidx.compose.ui.Modifier
import androidx.compose.ui.draw.clip
import androidx.compose.ui.graphics.Color
import androidx.compose.ui.graphics.SolidColor
import androidx.compose.ui.res.stringResource
import androidx.compose.ui.semantics.Role
import androidx.compose.ui.semantics.contentDescription
import androidx.compose.ui.semantics.role
import androidx.compose.ui.semantics.semantics
import androidx.compose.ui.semantics.stateDescription
import androidx.compose.ui.text.font.FontWeight
import androidx.compose.ui.text.input.ImeAction
import androidx.compose.ui.text.style.TextDecoration
import androidx.compose.ui.text.style.TextOverflow
import androidx.compose.ui.unit.dp
import com.pico.spatial.ui.design.Button
import com.pico.spatial.ui.design.ButtonDefaults
import com.pico.spatial.ui.design.PicoTheme
import com.pico.spatial.ui.design.Text
import com.pico.spatial.ui.foundation.hover.spatialHoverEffect
import java.time.Instant
import java.time.ZoneId
import persona.core.contracts.SecondOpinionKind
import persona.core.contracts.SecondOpinionOutcome
import persona.core.contracts.SecondOpinionRequest
import persona.core.contracts.Session
import persona.core.contracts.SessionKey
import persona.core.contracts.Todo
import persona.core.contracts.api.TodoHistoryCursor
import persona.spacepro.R
import persona.spacepro.state.GlanceDue
import persona.spacepro.state.OverviewGlance
import persona.spacepro.state.SpatialSecondOpinionState
import persona.spacepro.state.SpatialTodosModel
import persona.spacepro.state.SpatialTodosWorkbenchState

@OptIn(ExperimentalLayoutApi::class)
@Composable
internal fun SpatialTodosWorkbench(
    todos: List<Todo>,
    sessions: List<Session>,
    secondOpinions: Map<String, SpatialSecondOpinionState>,
    mutatingIds: Set<String>,
    creating: Boolean,
    todosState: SpatialTodosWorkbenchState = SpatialTodosWorkbenchState(),
    closedCursors: List<TodoHistoryCursor> = emptyList(),
    deepCallbacks: TodosDeepCallbacks = TodosDeepCallbacks(),
    badge: String?,
    loading: Boolean,
    canOpenWeb: Boolean,
    onRefresh: () -> Unit,
    onOpenWebView: () -> Unit,
    onCreateTodo: (title: String) -> Unit,
    onToggleDone: (todoId: String, done: Boolean) -> Unit,
    onRetryTodo: (todoId: String) -> Unit,
    onOpenAgentSession: (SessionKey) -> Unit,
    onAnswerTodoAsk: (todoId: String, askedAt: String, optionLabel: String) -> Unit,
    onStartTodoPlan: (planId: String, todoId: String) -> Unit,
    onDismissTodoPlan: (planId: String, todoId: String) -> Unit,
    onAcceptTodoDelivery: (todoId: String, askedAt: String) -> Unit,
    onRequestSecondOpinion: (targetKey: String, request: SecondOpinionRequest) -> Unit,
    modifier: Modifier = Modifier,
) {
    val palette = LocalSpatialPalette.current
    val confirmHaptic = rememberSpatialConfirmHaptic()
    val playSound = rememberSpatialAudioFeedback()
    var filter by rememberSaveable { mutableStateOf(TodosWorkbenchFilter.Open) }
    var draftTitle by rememberSaveable { mutableStateOf("") }
    var expandedTodoId by rememberSaveable { mutableStateOf<String?>(null) }
    val sessionsByKey = remember(sessions) { sessions.associateBy(Session::key) }
    val baseVisible = remember(todos, filter, sessionsByKey) {
        SpatialWorkbenchModel.filterAndSortTodos(todos, filter, sessionsByKey)
    }
    val visible = remember(baseVisible, filter, todosState.historyTodos) {
        if (filter == TodosWorkbenchFilter.Done) {
            SpatialTodosModel.mergeDoneHistory(baseVisible, todosState.historyTodos)
        } else {
            baseVisible
        }
    }
    val batchableDecisions = remember(todos) { SpatialTodosModel.batchableDecisions(todos) }
    val effectiveCursors = remember(closedCursors, todosState.historyCursorProgress) {
        SpatialTodosModel.effectiveClosedCursors(closedCursors, todosState.historyCursorProgress)
    }
    val listState = rememberLazyListState()
    LaunchedEffect(filter) {
        listState.scrollToItem(0)
    }

    Column(
        modifier = modifier,
        verticalArrangement = Arrangement.spacedBy(SpatialTokens.GapMin),
    ) {
        WorkbenchActionToolbar(
            badge = badge,
            loading = loading,
            canOpenWeb = canOpenWeb,
            onRefresh = onRefresh,
            onOpenWebView = onOpenWebView,
        ) {
            WorkbenchFilterRow(
                labels = listOf(
                    stringResource(R.string.spacepro_todos_filter_open) to (filter == TodosWorkbenchFilter.Open),
                    stringResource(R.string.spacepro_todos_filter_waiting) to (filter == TodosWorkbenchFilter.Waiting),
                    stringResource(R.string.spacepro_todos_filter_done) to (filter == TodosWorkbenchFilter.Done),
                ),
                onSelectIndex = { idx ->
                    val next = when (idx) {
                        0 -> TodosWorkbenchFilter.Open
                        1 -> TodosWorkbenchFilter.Waiting
                        else -> TodosWorkbenchFilter.Done
                    }
                    if (next != filter) {
                        filter = next
                        if (todosState.feedback?.isError == false) {
                            deepCallbacks.onDismissFeedback()
                        }
                    }
                },
            )
        }

        val inputShape = RoundedCornerShape(SpatialTokens.ControlRadius)
        Row(
            modifier = Modifier
                .fillMaxWidth()
                .clip(inputShape)
                .background(palette.readingInset)
                .border(1.dp, palette.subtleBorder, inputShape)
                .padding(horizontal = 16.dp, vertical = 10.dp),
            verticalAlignment = Alignment.CenterVertically,
            horizontalArrangement = Arrangement.spacedBy(SpatialTokens.GapCozy),
        ) {
            val canAdd = draftTitle.trim().isNotEmpty() && !creating
            val submitTodo: () -> Unit = {
                val trimmed = draftTitle.trim()
                if (trimmed.isNotEmpty() && !creating) {
                    confirmHaptic()
                    playSound(SpatialSoundCue.Success)
                    onCreateTodo(trimmed)
                    draftTitle = ""
                }
            }
            Box(
                modifier = Modifier
                    .weight(1f)
                    .defaultMinSize(minHeight = SpatialTokens.CompactHitMin)
                    .padding(horizontal = 4.dp),
                contentAlignment = Alignment.CenterStart,
            ) {
                if (draftTitle.isEmpty()) {
                    Text(
                        text = stringResource(R.string.spacepro_todos_add_placeholder),
                        style = spatialBodyStyle(),
                        color = palette.secondaryInk,
                        maxLines = 1,
                    )
                }
                BasicTextField(
                    value = draftTitle,
                    onValueChange = { draftTitle = it },
                    singleLine = true,
                    textStyle = spatialBodyStyle().copy(color = PicoTheme.colorScheme.labelPrimary),
                    cursorBrush = SolidColor(palette.accent),
                    keyboardOptions = KeyboardOptions(imeAction = ImeAction.Done),
                    keyboardActions = KeyboardActions(onDone = { submitTodo() }),
                    modifier = Modifier.fillMaxWidth(),
                )
            }
            Button(
                onClick = submitTodo,
                enabled = canAdd,
                size = ButtonDefaults.Regular,
                modifier = Modifier.spatialHitTarget(),
                colors = ButtonDefaults.buttonColors(
                    containerColor = if (canAdd) palette.accent else palette.controlFill,
                    contentColor = if (canAdd) Color.White else palette.primaryInk,
                ),
            ) {
                Text(text = stringResource(R.string.spacepro_todos_add_action), style = spatialBodyStyle(), maxLines = 1)
            }
        }

        todosState.feedback?.let { fb ->
            SpatialTodoFeedbackBanner(
                feedback = fb,
                onDismiss = deepCallbacks.onDismissFeedback,
            )
        }

        if (visible.isEmpty() && !(filter == TodosWorkbenchFilter.Done && effectiveCursors.isNotEmpty())) {
            val emptyRes = when (filter) {
                TodosWorkbenchFilter.Open -> R.string.spacepro_todos_empty_open
                TodosWorkbenchFilter.Waiting -> R.string.spacepro_todos_empty_waiting
                TodosWorkbenchFilter.Done -> R.string.spacepro_todos_empty_done
            }
            WorkbenchEmptyCard(message = stringResource(emptyRes))
            return
        }

        val zone = remember { ZoneId.systemDefault() }
        val today = remember(visible) { Instant.now().atZone(zone).toLocalDate() }
        LazyColumn(
            state = listState,
            modifier = Modifier.weight(1f).fillMaxWidth(),
            contentPadding = PaddingValues(bottom = 140.dp),
            verticalArrangement = Arrangement.spacedBy(SpatialTokens.GapCozy),
        ) {
            if (filter == TodosWorkbenchFilter.Waiting && batchableDecisions.isNotEmpty()) {
                item(key = "todos_batch_decisions") {
                    SpatialTodoBatchDecisionsPanel(
                        items = batchableDecisions,
                        todosState = todosState,
                        callbacks = deepCallbacks,
                    )
                }
            }
            items(visible, key = { it.id }) { todo ->
                val busy = todo.id in mutatingIds || todo.id in todosState.mutatingTodoIds
                val waiting = SpatialWorkbenchModel.isTodoWaiting(todo) { key -> sessionsByKey[key] }
                val dueDay = OverviewGlance.dueDay(todo, zone)
                val dueTone = dueDay?.let { OverviewGlance.dueOf(it, today) }
                val activeAgent = todo.activeAgents.firstOrNull { it.machineId.isNotBlank() && it.sessionId.isNotBlank() }
                val toggleLabel = stringResource(
                    if (todo.isDone) R.string.spacepro_todos_reopen else R.string.spacepro_todos_mark_done,
                )

                Row(
                    modifier = Modifier
                        .fillMaxWidth()
                        .readingSurface(fill = if (waiting) palette.cautionContainer else palette.readingInset)
                        .padding(horizontal = 18.dp, vertical = 14.dp),
                    verticalAlignment = Alignment.Top,
                    horizontalArrangement = Arrangement.spacedBy(14.dp),
                ) {
                    Box(
                        modifier = Modifier
                            .spatialCompactHitTarget()
                            .clip(CircleShape)
                            .background(if (todo.isDone) palette.positiveText else palette.controlFill)
                            .border(
                                width = 1.5.dp,
                                color = if (todo.isDone) palette.positiveText else palette.tertiaryInk,
                                shape = CircleShape,
                            )
                            .spatialControlFocus(SpatialTokens.PillRadius)
                            .spatialHoverEffect()
                            .clickable(enabled = !busy, role = Role.Button) {
                                confirmHaptic()
                                playSound(if (todo.isDone) SpatialSoundCue.On else SpatialSoundCue.Success)
                                onToggleDone(todo.id, !todo.isDone)
                            }
                            .semantics {
                                contentDescription = toggleLabel
                                role = Role.Button
                            },
                        contentAlignment = Alignment.Center,
                    ) {
                        if (todo.isDone) {
                            SpatialLeadingIcon(drawableRes = R.drawable.ic_spacepro_check, tint = Color.White)
                        }
                    }

                    val expanded = expandedTodoId == todo.id
                    val openPlanId = todo.planId?.takeIf { it.isNotBlank() && !todo.isDone && todo.stage == "plan" }
                    val toggleExpanded: () -> Unit = {
                        expandedTodoId = if (expandedTodoId == todo.id) null else todo.id
                    }
                    val expandedStateDesc = stringResource(
                        if (expanded) R.string.spacepro_state_expanded else R.string.spacepro_state_collapsed,
                    )

                    Column(
                        modifier = Modifier
                            .weight(1f)
                            .semantics { stateDescription = expandedStateDesc }
                            .clickable(role = Role.Button, onClick = toggleExpanded),
                        verticalArrangement = Arrangement.spacedBy(8.dp),
                    ) {
                        Text(
                            text = todo.title,
                            style = spatialSubtitleStyle().copy(
                                textDecoration = if (todo.isDone) TextDecoration.LineThrough else TextDecoration.None,
                            ),
                            color = if (todo.isDone) PicoTheme.colorScheme.labelSecondary else PicoTheme.colorScheme.labelPrimary,
                            maxLines = 2,
                            overflow = TextOverflow.Ellipsis,
                        )

                        val summary = todo.ask?.question?.takeIf(String::isNotBlank)
                            ?: todo.wait?.reason?.takeIf(String::isNotBlank)
                            ?: todo.notes.takeIf(String::isNotBlank)
                        if (summary != null) {
                            Text(
                                text = summary,
                                style = spatialBodyStyle(),
                                color = PicoTheme.colorScheme.labelSecondary,
                                maxLines = if (expanded) 8 else 3,
                                overflow = TextOverflow.Ellipsis,
                            )
                        }

                        if (!todo.startError.isNullOrBlank()) {
                            Text(
                                text = todo.startError!!,
                                style = spatialMetaStyle(),
                                color = palette.dangerAccent,
                                maxLines = 2,
                                overflow = TextOverflow.Ellipsis,
                            )
                        }

                        FlowRow(
                            horizontalArrangement = Arrangement.spacedBy(8.dp),
                            verticalArrangement = Arrangement.spacedBy(6.dp),
                        ) {
                            if (waiting) {
                                WorkbenchTag(stringResource(R.string.spacepro_todos_waiting), palette.needsYouText)
                            }
                            if (dueTone == GlanceDue.Overdue && !todo.isDone) {
                                WorkbenchTag(stringResource(R.string.spacepro_todos_overdue), palette.dangerAccent)
                            } else if (dueDay != null && !todo.isDone) {
                                WorkbenchTag(dueDay.toString(), PicoTheme.colorScheme.labelSecondary)
                            }
                            if (todo.priority == "high" && !todo.isDone) {
                                WorkbenchTag(stringResource(R.string.spacepro_todos_priority_high), palette.workingText)
                            } else if (todo.priority == "low" && !todo.isDone) {
                                WorkbenchTag(stringResource(R.string.spacepro_todo_priority_low_tag), palette.tertiaryInk)
                            }
                            if (SpatialTodosModel.isJustFinished(todo)) {
                                WorkbenchTag(stringResource(R.string.spacepro_todo_just_finished_tag), palette.positiveText)
                            }
                            if (SpatialTodosModel.activeWatch(todo) != null) {
                                WorkbenchTag(stringResource(R.string.spacepro_todo_watching_tag), palette.accent)
                            }
                            todo.stage?.takeIf(String::isNotBlank)?.let { stage ->
                                WorkbenchTag(stage, PicoTheme.colorScheme.labelSecondary)
                            }
                            if (activeAgent != null) {
                                Button(
                                    onClick = { onOpenAgentSession(activeAgent.key) },
                                    size = ButtonDefaults.Regular,
                                    modifier = Modifier.spatialCompactHitTarget(),
                                    colors = ButtonDefaults.buttonColors(
                                        containerColor = palette.controlFill,
                                        contentColor = palette.primaryInk,
                                    ),
                                ) {
                                    Text(stringResource(R.string.spacepro_todos_open_agent), style = spatialMetaStyle(), maxLines = 1)
                                }
                            }
                            if (!todo.startError.isNullOrBlank() && !todo.isDone) {
                                Button(
                                    onClick = { onRetryTodo(todo.id) },
                                    enabled = !busy,
                                    size = ButtonDefaults.Regular,
                                    modifier = Modifier.spatialCompactHitTarget(),
                                    colors = ButtonDefaults.buttonColors(
                                        containerColor = palette.controlFill,
                                        contentColor = palette.primaryInk,
                                    ),
                                ) {
                                    Text(stringResource(R.string.spacepro_retry), style = spatialMetaStyle(), maxLines = 1)
                                }
                            }
                        }

                        if (expanded) {
                            val ask = todo.ask
                            val opinion = secondOpinions[todo.id]
                            var armedOption by remember(todo.id, ask?.askedAt) { mutableStateOf<String?>(null) }
                            Column(
                                modifier = Modifier
                                    .fillMaxWidth()
                                    .clip(RoundedCornerShape(SpatialTokens.ControlRadius))
                                    .background(palette.canvasSurface)
                                    .border(1.dp, palette.subtleBorder, RoundedCornerShape(SpatialTokens.ControlRadius))
                                    .padding(14.dp),
                                verticalArrangement = Arrangement.spacedBy(10.dp),
                            ) {
                                SpatialTodoManagePanel(
                                    todo = todo,
                                    busy = busy,
                                    todosState = todosState,
                                    zone = zone,
                                    today = today,
                                    callbacks = deepCallbacks,
                                )
                                ask?.whyOwner?.takeIf(String::isNotBlank)?.let { reason ->
                                    Text(
                                        text = todoWhyOwnerLabel(reason),
                                        style = spatialMetaStyle(),
                                        color = PicoTheme.colorScheme.labelSecondary,
                                    )
                                }
                                ask?.background?.takeIf(String::isNotBlank)?.let { bg ->
                                    Text(
                                        text = bg,
                                        style = spatialBodyStyle(),
                                        color = PicoTheme.colorScheme.labelPrimary,
                                    )
                                }
                                if (ask != null && !todo.isDone) {
                                    val isBlocked = ask.delivery.equals("blocked", ignoreCase = true)
                                    val allOpts = ask.options.orEmpty().filter { it.label.isNotBlank() }
                                    val isDecision = ask.outcome == "decide" || allOpts.isNotEmpty()
                                    val requiresConfirm = ask.whyOwner == "irreversible" || ask.whyOwner == "visible_to_others"
                                    val allowedLabels = if (isBlocked) {
                                        listOfNotNull(ask.chosen?.trim()?.takeIf(String::isNotEmpty))
                                    } else {
                                        allOpts.map { it.label }
                                    }
                                    if (isBlocked) {
                                        Text(
                                            text = stringResource(R.string.spacepro_todos_blocked_delivery),
                                            style = spatialMetaStyle(),
                                            color = palette.workingText,
                                        )
                                    }
                                    if (allowedLabels.isNotEmpty()) {
                                        FlowRow(
                                            horizontalArrangement = Arrangement.spacedBy(8.dp),
                                            verticalArrangement = Arrangement.spacedBy(8.dp),
                                        ) {
                                            allowedLabels.forEach { optLabel ->
                                                val isArmed = requiresConfirm && armedOption == optLabel
                                                val confirm: () -> Unit = {
                                                    if (requiresConfirm && armedOption != optLabel) {
                                                        confirmHaptic()
                                                        armedOption = optLabel
                                                    } else {
                                                        armedOption = null
                                                        confirmHaptic()
                                                        playSound(SpatialSoundCue.Success)
                                                        onAnswerTodoAsk(todo.id, ask.askedAt, optLabel)
                                                    }
                                                }
                                                Button(
                                                    onClick = confirm,
                                                    enabled = !busy,
                                                    size = ButtonDefaults.Regular,
                                                    modifier = Modifier.spatialCompactHitTarget(),
                                                    colors = ButtonDefaults.buttonColors(
                                                        containerColor = if (isArmed) palette.dangerAccent else palette.accent,
                                                        contentColor = Color.White,
                                                    ),
                                                ) {
                                                    Text(
                                                        text = if (isArmed) {
                                                            stringResource(R.string.spacepro_todos_confirm_option, optLabel)
                                                        } else {
                                                            optLabel
                                                        },
                                                        style = spatialMetaStyle(),
                                                        maxLines = 1,
                                                    )
                                                }
                                            }
                                            if (ask.outcome == "decide") {
                                                val expand: () -> Unit = {
                                                    onRequestSecondOpinion(
                                                        todo.id,
                                                        SecondOpinionRequest(
                                                            kind = SecondOpinionKind.Decision,
                                                            todoId = todo.id,
                                                        ),
                                                    )
                                                }
                                                Button(
                                                    onClick = expand,
                                                    enabled = opinion?.requesting != true,
                                                    size = ButtonDefaults.Regular,
                                                    modifier = Modifier.spatialCompactHitTarget(),
                                                    colors = ButtonDefaults.buttonColors(
                                                        containerColor = palette.controlFill,
                                                        contentColor = palette.primaryInk,
                                                    ),
                                                ) {
                                                    Text(
                                                        text = stringResource(
                                                            if (opinion?.requesting == true) R.string.spacepro_second_opinion_running
                                                            else R.string.spacepro_second_opinion_action,
                                                        ),
                                                        style = spatialMetaStyle(),
                                                        maxLines = 1,
                                                    )
                                                }
                                            }
                                        }
                                    }
                                    // Brief delivery acceptance ONLY for non-decision asks so optionless accept never approves a decision.
                                    if (!isDecision && !isBlocked && ask.askedAt.isNotBlank() &&
                                        (todo.stage == "review" || todo.stage == "verify" || todo.delivery != null)
                                    ) {
                                        val approve: () -> Unit = {
                                            confirmHaptic()
                                            playSound(SpatialSoundCue.Success)
                                            onAcceptTodoDelivery(todo.id, ask.askedAt)
                                        }
                                        Button(
                                            onClick = approve,
                                            enabled = !busy,
                                            size = ButtonDefaults.Regular,
                                            modifier = Modifier.spatialCompactHitTarget(),
                                            colors = ButtonDefaults.buttonColors(
                                                containerColor = palette.accent,
                                                contentColor = Color.White,
                                            ),
                                        ) {
                                            Text(
                                                text = stringResource(R.string.spacepro_todos_accept_delivery),
                                                style = spatialMetaStyle(),
                                                maxLines = 1,
                                            )
                                        }
                                    }
                                }
                                if (openPlanId != null) {
                                    FlowRow(
                                        horizontalArrangement = Arrangement.spacedBy(8.dp),
                                        verticalArrangement = Arrangement.spacedBy(8.dp),
                                    ) {
                                        val approve: () -> Unit = {
                                            confirmHaptic()
                                            playSound(SpatialSoundCue.Success)
                                            onStartTodoPlan(openPlanId, todo.id)
                                        }
                                        val dismiss: () -> Unit = {
                                            confirmHaptic()
                                            onDismissTodoPlan(openPlanId, todo.id)
                                        }
                                        val expand: () -> Unit = {
                                            onRequestSecondOpinion(
                                                todo.id,
                                                SecondOpinionRequest(
                                                    kind = SecondOpinionKind.Plan,
                                                    planId = openPlanId,
                                                ),
                                            )
                                        }
                                        Button(
                                            onClick = approve,
                                            enabled = !busy,
                                            size = ButtonDefaults.Regular,
                                            modifier = Modifier.spatialCompactHitTarget(),
                                            colors = ButtonDefaults.buttonColors(
                                                containerColor = palette.accent,
                                                contentColor = Color.White,
                                            ),
                                        ) {
                                            Text(
                                                text = stringResource(R.string.spacepro_todos_start_plan),
                                                style = spatialMetaStyle(),
                                                maxLines = 1,
                                            )
                                        }
                                        Button(
                                            onClick = dismiss,
                                            enabled = !busy,
                                            size = ButtonDefaults.Regular,
                                            modifier = Modifier.spatialCompactHitTarget(),
                                            colors = ButtonDefaults.buttonColors(
                                                containerColor = palette.controlFill,
                                                contentColor = palette.primaryInk,
                                            ),
                                        ) {
                                            Text(
                                                text = stringResource(R.string.spacepro_todos_dismiss_plan),
                                                style = spatialMetaStyle(),
                                                maxLines = 1,
                                            )
                                        }
                                        Button(
                                            onClick = expand,
                                            enabled = opinion?.requesting != true,
                                            size = ButtonDefaults.Regular,
                                            modifier = Modifier.spatialCompactHitTarget(),
                                            colors = ButtonDefaults.buttonColors(
                                                containerColor = palette.controlFill,
                                                contentColor = palette.primaryInk,
                                            ),
                                        ) {
                                            Text(
                                                text = stringResource(
                                                    if (opinion?.requesting == true) R.string.spacepro_second_opinion_running
                                                    else R.string.spacepro_second_opinion_action,
                                                ),
                                                style = spatialMetaStyle(),
                                                maxLines = 1,
                                            )
                                        }
                                    }
                                }
                                if (opinion != null) {
                                    opinion.error?.takeIf(String::isNotBlank)?.let { errMsg ->
                                        Text(
                                            text = errMsg,
                                            style = spatialMetaStyle(),
                                            color = palette.dangerAccent,
                                        )
                                    }
                                    opinion.response?.let { resp ->
                                        Column(verticalArrangement = Arrangement.spacedBy(6.dp)) {
                                            Text(
                                                text = listOfNotNull(
                                                    stringResource(
                                                        if (resp.outcome == SecondOpinionOutcome.BlockingFound) {
                                                            R.string.spacepro_second_opinion_blocking
                                                        } else {
                                                            R.string.spacepro_second_opinion_no_blocking
                                                        },
                                                    ),
                                                    resp.model.takeIf(String::isNotBlank),
                                                ).joinToString(" · "),
                                                style = spatialMetaStyle().copy(fontWeight = FontWeight.SemiBold),
                                                color = if (resp.outcome == SecondOpinionOutcome.BlockingFound) {
                                                    palette.dangerAccent
                                                } else {
                                                    palette.secondaryInk
                                                },
                                            )
                                            if (resp.summary.isNotBlank()) {
                                                Text(
                                                    text = resp.summary,
                                                    style = spatialBodyStyle(),
                                                    color = PicoTheme.colorScheme.labelPrimary,
                                                )
                                            }
                                            if (resp.reportMarkdown.isNotBlank()) {
                                                SpatialMarkdownText(markdown = resp.reportMarkdown)
                                            }
                                            Text(
                                                text = stringResource(R.string.spacepro_review_advisory_only),
                                                style = spatialMetaStyle(),
                                                color = palette.tertiaryInk,
                                            )
                                        }
                                    }
                                }
                            }
                        }
                    }
                }
            }
            if (filter == TodosWorkbenchFilter.Done && (effectiveCursors.isNotEmpty() || !todosState.historyError.isNullOrBlank())) {
                item(key = "todos_history_footer") {
                    SpatialTodoHistoryFooter(
                        hasMore = effectiveCursors.isNotEmpty(),
                        loading = todosState.historyLoading,
                        error = todosState.historyError,
                        onLoadMore = deepCallbacks.onLoadMoreHistory,
                    )
                }
            }
        }
    }
}

@Composable
private fun todoWhyOwnerLabel(code: String): String = when (code.trim().lowercase()) {
    "irreversible" -> stringResource(R.string.spacepro_todos_why_irreversible)
    "visible_to_others" -> stringResource(R.string.spacepro_todos_why_visible)
    "preference" -> stringResource(R.string.spacepro_todos_why_preference)
    "scope" -> stringResource(R.string.spacepro_todos_why_scope)
    "policy" -> stringResource(R.string.spacepro_todos_why_policy)
    else -> code
}
