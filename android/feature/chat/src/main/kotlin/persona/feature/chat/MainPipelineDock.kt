package persona.feature.chat

import androidx.annotation.StringRes
import androidx.compose.foundation.background
import androidx.compose.foundation.clickable
import androidx.compose.foundation.horizontalScroll
import androidx.compose.foundation.layout.Arrangement
import androidx.compose.foundation.layout.Box
import androidx.compose.foundation.layout.Column
import androidx.compose.foundation.layout.Row
import androidx.compose.foundation.layout.Spacer
import androidx.compose.foundation.layout.fillMaxWidth
import androidx.compose.foundation.layout.height
import androidx.compose.foundation.layout.heightIn
import androidx.compose.foundation.layout.padding
import androidx.compose.foundation.layout.size
import androidx.compose.foundation.layout.width
import androidx.compose.foundation.rememberScrollState
import androidx.compose.foundation.shape.CircleShape
import androidx.compose.foundation.shape.RoundedCornerShape
import androidx.compose.foundation.verticalScroll
import androidx.compose.material3.Text
import androidx.compose.runtime.Composable
import androidx.compose.runtime.getValue
import androidx.compose.runtime.mutableStateOf
import androidx.compose.runtime.remember
import androidx.compose.runtime.setValue
import androidx.compose.ui.Alignment
import androidx.compose.ui.Modifier
import androidx.compose.ui.draw.clip
import androidx.compose.ui.graphics.Color
import androidx.compose.ui.platform.testTag
import androidx.compose.ui.res.stringResource
import androidx.compose.ui.semantics.Role
import androidx.compose.ui.semantics.contentDescription
import androidx.compose.ui.semantics.semantics
import androidx.compose.ui.semantics.stateDescription
import androidx.compose.ui.text.style.TextOverflow
import persona.core.contracts.Todo
import persona.core.contracts.api.SUPERVISE_ROLE
import persona.core.contracts.generated.RolePipelineSeatState
import persona.core.contracts.generated.RolePipelineStageKind
import persona.core.contracts.generated.RolePipelineState
import persona.core.contracts.generated.RolePipelineSummary
import persona.core.contracts.generated.RolePipelineSummarySeat
import persona.core.contracts.generated.RolePipelineSummaryStage
import persona.core.designsystem.JAction
import persona.core.designsystem.JCard
import persona.core.designsystem.JChip
import persona.core.designsystem.JIcon
import persona.core.designsystem.JIconButton
import persona.core.designsystem.JMenu
import persona.core.designsystem.JRow
import persona.core.designsystem.PersonaTheme
import persona.core.designsystem.Tokens
import persona.core.designsystem.icons.PersonaIcons
import persona.core.domain.tasks.TriageStatus

internal enum class RolePipelineStop { Interrupted, UsageLimit, Failed }

internal data class RolePipelineDockItem(
    val todo: Todo,
    val summary: RolePipelineSummary,
    val stopped: RolePipelineStop? = null,
)

/** Pure scoping, urgency ordering, stopped detection, and label mapping for role-orchestration pipelines. */
internal object MainPipelineDockLogic {
    const val MAX_MICRO_SEGMENTS = 6

    fun isActiveState(state: RolePipelineState): Boolean =
        state != RolePipelineState.Completed && state != RolePipelineState.Cancelled

    /** Matches server/internal/assistant/rolepipeline/rules.go:367-380. */
    fun canHotSwap(summary: RolePipelineSummary): Boolean {
        if (summary.state != RolePipelineState.Running &&
            summary.state != RolePipelineState.Rework &&
            summary.state != RolePipelineState.Ready
        ) {
            return false
        }
        return currentStage(summary)?.verifySeats.orEmpty().isEmpty()
    }

    fun stoppedState(state: RolePipelineState, taskStatus: TriageStatus?): RolePipelineStop? {
        if (state != RolePipelineState.Ready && state != RolePipelineState.Running && state != RolePipelineState.Rework) {
            return null
        }
        return when (taskStatus) {
            TriageStatus.Interrupted -> RolePipelineStop.Interrupted
            TriageStatus.UsageLimit -> RolePipelineStop.UsageLimit
            TriageStatus.Failed -> RolePipelineStop.Failed
            else -> null
        }
    }

    /** Unified conversation scoping shared by the Dock Live Capsule and the In Progress tray header pulse. */
    fun belongsToConversation(todo: Todo, conversation: String, isMain: Boolean, manager: String?): Boolean {
        if (todo.rolePipeline == null) return false
        if (!manager.isNullOrBlank() && !todo.manager.isNullOrBlank() && todo.manager != manager) return false
        if (isMain) return true
        if (!todo.effectiveDirectionId.isNullOrBlank() && todo.effectiveDirectionId == conversation) return true
        if (!todo.directionId.isNullOrBlank() && todo.directionId == conversation) return true
        val sup = todo.supervision?.supervisor
        if (!sup.isNullOrBlank() && sup == conversation) return true
        return todo.origin == conversation
    }

    /** Urgency order: needs_user/stopped > rework > running > ready > pending_review > completed. */
    fun urgencyRank(state: RolePipelineState, stopped: RolePipelineStop?): Int {
        if (stopped != null || state == RolePipelineState.NeedsUser) return 0
        return when (state) {
            RolePipelineState.Rework -> 1
            RolePipelineState.Running -> 2
            RolePipelineState.Ready -> 3
            RolePipelineState.PendingReview -> 4
            RolePipelineState.Completed -> 5
            RolePipelineState.Cancelled -> 6
            is RolePipelineState.Unknown -> 3
        }
    }

    fun visiblePipelines(
        todos: List<Todo>,
        conversation: String,
        isMain: Boolean,
        manager: String?,
        lingerIds: Set<String> = emptySet(),
        statusOf: (Todo) -> TriageStatus? = { null },
    ): List<RolePipelineDockItem> = todos.mapNotNull { todo ->
        val summary = todo.rolePipeline ?: return@mapNotNull null
        if (!belongsToConversation(todo, conversation, isMain, manager)) return@mapNotNull null
        val active = isActiveState(summary.state)
        val lingering = summary.state == RolePipelineState.Completed && todo.id in lingerIds
        if (!active && !lingering) return@mapNotNull null
        RolePipelineDockItem(todo, summary, stoppedState(summary.state, statusOf(todo)))
    }.sortedWith(
        compareBy<RolePipelineDockItem> { urgencyRank(it.summary.state, it.stopped) }
            .thenByDescending { it.summary.updatedAt }
            .thenBy { it.todo.id },
    )

    fun activeCount(todos: List<Todo>, conversation: String, isMain: Boolean, manager: String?): Int =
        todos.count { todo ->
            val summary = todo.rolePipeline ?: return@count false
            isActiveState(summary.state) && belongsToConversation(todo, conversation, isMain, manager)
        }

    fun currentStage(summary: RolePipelineSummary): RolePipelineSummaryStage? =
        summary.stages.firstOrNull { it.current == true }
            ?: summary.stages.getOrNull(summary.current.coerceIn(0, (summary.stages.size - 1).coerceAtLeast(0)))

    fun stepDisplay(summary: RolePipelineSummary): Pair<Int, Int> {
        val total = maxOf(summary.total, summary.stages.size, 1)
        val step = (summary.current + 1).coerceIn(1, total)
        return step to total
    }

    @StringRes
    fun stageKindRes(kind: RolePipelineStageKind?): Int = when (kind) {
        RolePipelineStageKind.Investigate -> R.string.chat_plan_pipeline_kind_investigate
        RolePipelineStageKind.Design -> R.string.chat_plan_pipeline_kind_design
        RolePipelineStageKind.Implement -> R.string.chat_plan_pipeline_kind_implement
        RolePipelineStageKind.Verify -> R.string.chat_plan_pipeline_kind_verify
        RolePipelineStageKind.Review -> R.string.chat_plan_pipeline_kind_review
        RolePipelineStageKind.Custom -> R.string.chat_plan_pipeline_kind_custom
        is RolePipelineStageKind.Unknown, null -> R.string.chat_pipeline_stage
    }

    @StringRes
    fun stateLabelRes(state: RolePipelineState, stopped: RolePipelineStop? = null): Int = when (stopped) {
        RolePipelineStop.Interrupted -> R.string.chat_pipeline_state_interrupted
        RolePipelineStop.UsageLimit -> R.string.chat_pipeline_state_usage_limit
        RolePipelineStop.Failed -> R.string.chat_pipeline_state_failed
        null -> when (state) {
            RolePipelineState.Ready -> R.string.chat_pipeline_state_queued
            RolePipelineState.Running -> R.string.chat_pipeline_state_running
            RolePipelineState.Rework -> R.string.chat_pipeline_state_rework
            RolePipelineState.PendingReview -> R.string.chat_pipeline_state_pending_review
            RolePipelineState.NeedsUser -> R.string.chat_pipeline_state_needs_user
            RolePipelineState.Completed -> R.string.chat_pipeline_state_completed
            RolePipelineState.Cancelled -> R.string.chat_pipeline_state_cancelled
            is RolePipelineState.Unknown -> R.string.chat_pipeline_stage
        }
    }

    @StringRes
    fun seatStateRes(state: RolePipelineSeatState): Int = when (state) {
        RolePipelineSeatState.Pending -> R.string.chat_pipeline_seat_pending
        RolePipelineSeatState.Running -> R.string.chat_pipeline_seat_running
        RolePipelineSeatState.Passed -> R.string.chat_pipeline_seat_passed
        RolePipelineSeatState.Changes -> R.string.chat_pipeline_seat_changes
        RolePipelineSeatState.Failed -> R.string.chat_pipeline_seat_failed
        is RolePipelineSeatState.Unknown -> R.string.chat_pipeline_seat_pending
    }

    fun roleTag(raw: String): String {
        val trimmed = raw.trim()
        if (trimmed.isEmpty()) return ""
        return if (trimmed.startsWith("@")) trimmed else "@$trimmed"
    }
}

@Composable
internal fun MicroStageBar(
    summary: RolePipelineSummary,
    stopped: RolePipelineStop? = null,
    modifier: Modifier = Modifier,
) {
    val palette = PersonaTheme.palette
    val count = maxOf(summary.stages.size, summary.total, 1).coerceAtMost(MainPipelineDockLogic.MAX_MICRO_SEGMENTS)
    Row(modifier, horizontalArrangement = Arrangement.spacedBy(Tokens.Space.xxs), verticalAlignment = Alignment.CenterVertically) {
        for (index in 0 until count) {
            val stage = summary.stages.getOrNull(index)
            val isDone = summary.state == RolePipelineState.Completed || stage?.done == true || index < summary.current
            val isCurrent = !isDone && (stage?.current == true || index == summary.current)
            val color = when {
                isDone -> palette.positive
                isCurrent && (stopped != null || summary.state == RolePipelineState.NeedsUser) -> palette.danger.dot
                isCurrent && (summary.state == RolePipelineState.Rework || stage?.sentBack == true) -> palette.caution
                isCurrent && summary.state == RolePipelineState.PendingReview -> palette.positive
                isCurrent && summary.state == RolePipelineState.Ready -> palette.line
                isCurrent -> palette.accent
                else -> palette.line
            }
            Box(
                Modifier
                    .width(Tokens.Size.dotL)
                    .height(Tokens.Size.bar)
                    .clip(CircleShape)
                    .background(color),
            )
        }
    }
}

@Composable
internal fun PipelineLaunchReceipt(
    summary: RolePipelineSummary,
    stopped: RolePipelineStop? = null,
    modifier: Modifier = Modifier,
) {
    val palette = PersonaTheme.palette
    val (step, total) = MainPipelineDockLogic.stepDisplay(summary)
    val currentLabel = stringResource(MainPipelineDockLogic.stageKindRes(MainPipelineDockLogic.currentStage(summary)?.kind))
    val stageLine = summary.stages.map { stringResource(MainPipelineDockLogic.stageKindRes(it.kind)) }.joinToString(" › ")
    val text = if (summary.state == RolePipelineState.Completed) {
        stringResource(R.string.chat_pipeline_state_completed)
    } else {
        stringResource(R.string.chat_pipeline_receipt, currentLabel, step, total, stageLine)
    }
    Row(
        modifier.testTag("handoff-pipeline-receipt").semantics(mergeDescendants = true) {},
        horizontalArrangement = Arrangement.spacedBy(Tokens.Space.xs),
        verticalAlignment = Alignment.CenterVertically,
    ) {
        MicroStageBar(summary, stopped)
        Text(
            text = text,
            style = PersonaTheme.type.caption,
            color = palette.ink2,
            maxLines = 1,
            overflow = TextOverflow.Ellipsis,
        )
    }
}

@Composable
internal fun RolePipelineMiniRail(
    summary: RolePipelineSummary,
    stopped: RolePipelineStop? = null,
    modifier: Modifier = Modifier,
) {
    val palette = PersonaTheme.palette
    val (step, total) = MainPipelineDockLogic.stepDisplay(summary)
    val currentLabel = stringResource(MainPipelineDockLogic.stageKindRes(MainPipelineDockLogic.currentStage(summary)?.kind))
    val statusText = stringResource(MainPipelineDockLogic.stateLabelRes(summary.state, stopped))
    val statusColor: Color = when {
        stopped != null || summary.state == RolePipelineState.NeedsUser -> palette.danger.text
        summary.state == RolePipelineState.Rework -> palette.cautionText
        summary.state == RolePipelineState.Completed || summary.state == RolePipelineState.PendingReview -> palette.positive
        summary.state == RolePipelineState.Ready -> palette.ink3
        else -> palette.accent
    }
    Row(
        modifier.testTag("pipeline-mini-rail").semantics(mergeDescendants = true) {},
        horizontalArrangement = Arrangement.spacedBy(Tokens.Space.xs),
        verticalAlignment = Alignment.CenterVertically,
    ) {
        MicroStageBar(summary, stopped)
        Text(
            text = stringResource(R.string.chat_pipeline_dock_single_stage, currentLabel, step, total),
            style = PersonaTheme.type.micro,
            color = palette.ink,
            maxLines = 1,
        )
        Text(text = "·", style = PersonaTheme.type.micro, color = palette.ink3, maxLines = 1)
        Text(
            text = statusText,
            style = PersonaTheme.type.micro,
            color = statusColor,
            maxLines = 1,
            overflow = TextOverflow.Ellipsis,
        )
    }
}

@Composable
internal fun MainPipelineDockCapsule(
    items: List<RolePipelineDockItem>,
    expanded: Boolean,
    handoffFlash: String? = null,
    onToggle: () -> Unit,
    modifier: Modifier = Modifier,
) {
    val palette = PersonaTheme.palette
    val isAlert = items.any { it.stopped != null || it.summary.state == RolePipelineState.NeedsUser }
    val isRework = !isAlert && items.any { it.summary.state == RolePipelineState.Rework }
    val allGreen = items.isNotEmpty() && items.all {
        it.summary.state == RolePipelineState.Completed || it.summary.state == RolePipelineState.PendingReview
    }
    val labelText = handoffFlash ?: if (items.size == 1) {
        val single = items.first()
        val rp = single.summary
        val (step, total) = MainPipelineDockLogic.stepDisplay(rp)
        val kindWord = stringResource(MainPipelineDockLogic.stageKindRes(MainPipelineDockLogic.currentStage(rp)?.kind))
        when {
            rp.state == RolePipelineState.Completed -> stringResource(
                R.string.chat_pipeline_dock_single_state,
                stringResource(R.string.chat_pipeline_state_completed),
                total,
                total,
            )
            rp.state == RolePipelineState.PendingReview -> stringResource(
                R.string.chat_pipeline_dock_single_state,
                stringResource(R.string.chat_pipeline_state_pending_review),
                total,
                total,
            )
            single.stopped != null || rp.state == RolePipelineState.NeedsUser -> stringResource(
                R.string.chat_pipeline_dock_single_alert,
                stringResource(MainPipelineDockLogic.stateLabelRes(rp.state, single.stopped)),
                kindWord,
                step,
                total,
            )
            rp.state == RolePipelineState.Rework -> stringResource(
                R.string.chat_pipeline_dock_single_alert,
                stringResource(R.string.chat_pipeline_state_rework),
                kindWord,
                step,
                total,
            )
            rp.state == RolePipelineState.Ready -> stringResource(
                R.string.chat_pipeline_dock_single_state,
                stringResource(R.string.chat_pipeline_state_queued),
                step,
                total,
            )
            else -> stringResource(R.string.chat_pipeline_dock_single_stage, kindWord, step, total)
        }
    } else {
        val needsCount = items.count { it.stopped != null || it.summary.state == RolePipelineState.NeedsUser }
        val reworkCount = items.count { it.summary.state == RolePipelineState.Rework }
        when {
            needsCount > 0 -> stringResource(R.string.chat_pipeline_dock_multi_needs, items.size, needsCount)
            reworkCount > 0 -> stringResource(R.string.chat_pipeline_dock_multi_rework, items.size, reworkCount)
            else -> stringResource(R.string.chat_pipeline_dock_multi, items.size)
        }
    }
    val expandDesc = stringResource(if (expanded) R.string.chat_pipeline_dock_collapse else R.string.chat_pipeline_dock_expand)
    val bg = if (expanded) palette.sunken else palette.surfaceOpaque
    val dotColor = when {
        isAlert -> palette.danger.dot
        isRework -> palette.caution
        allGreen -> palette.positive
        else -> palette.accent
    }
    Row(
        modifier = modifier
            .testTag("pipeline-dock-capsule")
            .heightIn(min = Tokens.Size.wellXS)
            .clip(CircleShape)
            .background(bg)
            .clickable(role = Role.Button, onClick = onToggle)
            .semantics {
                contentDescription = labelText
                stateDescription = expandDesc
            }
            .padding(horizontal = Tokens.Space.m, vertical = Tokens.Space.xs),
        horizontalArrangement = Arrangement.spacedBy(Tokens.Space.xs),
        verticalAlignment = Alignment.CenterVertically,
    ) {
        if (items.size == 1) {
            MicroStageBar(items.first().summary, items.first().stopped)
        } else {
            Box(Modifier.size(Tokens.Size.dotS).clip(CircleShape).background(dotColor))
        }
        Text(
            text = labelText,
            style = PersonaTheme.type.caption,
            color = palette.ink,
            maxLines = 1,
            overflow = TextOverflow.Ellipsis,
        )
        JIcon(
            icon = if (expanded) PersonaIcons.expand else PersonaIcons.collapse,
            contentDescription = null,
            size = Tokens.Size.markXS,
            tint = palette.ink3,
            decorative = true,
        )
    }
}

@Composable
internal fun MainPipelineDockCard(
    items: List<RolePipelineDockItem>,
    selectedId: String?,
    onSelect: (String?) -> Unit,
    onOpenTask: (Todo) -> Unit,
    onSwapRole: (Todo, String) -> Unit,
    onCollapse: () -> Unit,
    modifier: Modifier = Modifier,
) {
    val palette = PersonaTheme.palette
    val single = if (items.size == 1) items.first() else items.firstOrNull { it.todo.id == selectedId }
    JCard(
        modifier = modifier.fillMaxWidth().testTag("pipeline-dock-card"),
        padding = Tokens.Space.m,
    ) {
        Column(verticalArrangement = Arrangement.spacedBy(Tokens.Space.s)) {
            Row(
                Modifier.fillMaxWidth(),
                verticalAlignment = Alignment.CenterVertically,
                horizontalArrangement = Arrangement.spacedBy(Tokens.Space.xs),
            ) {
                if (single != null && items.size > 1) {
                    JIconButton(
                        icon = PersonaIcons.back,
                        contentDescription = stringResource(R.string.chat_pipeline_dock_all),
                        onClick = { onSelect(null) },
                        modifier = Modifier.testTag("pipeline-dock-back"),
                        raised = false,
                        tint = palette.ink2,
                    )
                }
                Text(
                    text = single?.todo?.title ?: stringResource(R.string.chat_pipeline_dock_title_multi, items.size),
                    style = PersonaTheme.type.bodyStrong,
                    color = palette.ink,
                    maxLines = 1,
                    overflow = TextOverflow.Ellipsis,
                    modifier = Modifier.weight(1f),
                )
                JIconButton(
                    icon = PersonaIcons.expand,
                    contentDescription = stringResource(R.string.chat_pipeline_dock_collapse),
                    onClick = onCollapse,
                    modifier = Modifier.testTag("pipeline-dock-collapse"),
                    raised = false,
                    tint = palette.ink3,
                )
            }
            if (single != null) {
                SinglePipelineBody(single, onOpenTask, onSwapRole)
            } else {
                Column(
                    Modifier.heightIn(max = Tokens.Size.box280).verticalScroll(rememberScrollState()),
                    verticalArrangement = Arrangement.spacedBy(Tokens.Space.xs),
                ) {
                    items.forEach { item ->
                        JRow(
                            modifier = Modifier.testTag("pipeline-dock-row-${item.todo.id}"),
                            onClick = { onSelect(item.todo.id) },
                            chevron = true,
                        ) {
                            Column(verticalArrangement = Arrangement.spacedBy(Tokens.Space.xxs)) {
                                Text(
                                    text = item.todo.title,
                                    style = PersonaTheme.type.bodyStrong,
                                    color = palette.ink,
                                    maxLines = 1,
                                    overflow = TextOverflow.Ellipsis,
                                )
                                RolePipelineMiniRail(item.summary, item.stopped)
                            }
                        }
                    }
                }
            }
        }
    }
}

@Composable
private fun SinglePipelineBody(
    item: RolePipelineDockItem,
    onOpenTask: (Todo) -> Unit,
    onSwapRole: (Todo, String) -> Unit,
) {
    val palette = PersonaTheme.palette
    val summary = item.summary
    val currentStage = MainPipelineDockLogic.currentStage(summary)
    val roleTag = currentStage?.role?.raw?.let(MainPipelineDockLogic::roleTag).orEmpty()
    val catalog = LocalCollaborationRoles.current?.catalog.orEmpty()
    var swapMenuOpen by remember { mutableStateOf(false) }

    Column(verticalArrangement = Arrangement.spacedBy(Tokens.Space.s)) {
        Row(
            horizontalArrangement = Arrangement.spacedBy(Tokens.Space.s),
            verticalAlignment = Alignment.CenterVertically,
        ) {
            RolePipelineMiniRail(summary, item.stopped)
            if (summary.reworkRounds > 0) {
                Text(
                    text = stringResource(
                        R.string.chat_pipeline_dock_round,
                        summary.reworkRounds,
                        maxOf(summary.maxReworkRounds, summary.reworkRounds),
                    ),
                    style = PersonaTheme.type.micro,
                    color = palette.cautionText,
                    maxLines = 1,
                )
            }
        }
        Row(
            Modifier.horizontalScroll(rememberScrollState()),
            horizontalArrangement = Arrangement.spacedBy(Tokens.Space.xs),
            verticalAlignment = Alignment.CenterVertically,
        ) {
            summary.stages.forEachIndexed { index, stage ->
                PipelineStagePill(stage, index, summary, item.stopped)
            }
        }
        val seats = currentStage?.verifySeats.orEmpty()
        if (seats.isNotEmpty()) {
            Row(
                Modifier.horizontalScroll(rememberScrollState()),
                horizontalArrangement = Arrangement.spacedBy(Tokens.Space.xs),
                verticalAlignment = Alignment.CenterVertically,
            ) {
                seats.forEach { seat -> VerifySeatPill(seat) }
            }
        }
        if (roleTag.isNotEmpty()) {
            Text(
                text = stringResource(R.string.chat_pipeline_dock_active_role, roleTag),
                style = PersonaTheme.type.caption,
                color = palette.ink2,
                maxLines = 1,
                overflow = TextOverflow.Ellipsis,
            )
        }
        val finding = summary.lastFinding
        if (!finding.isNullOrBlank()) {
            Text(
                text = finding,
                style = PersonaTheme.type.caption,
                color = palette.cautionText,
                maxLines = 2,
                overflow = TextOverflow.Ellipsis,
            )
        }
        Row(
            horizontalArrangement = Arrangement.spacedBy(Tokens.Space.s),
            verticalAlignment = Alignment.CenterVertically,
        ) {
            JChip(
                text = stringResource(R.string.chat_pipeline_dock_details),
                onClick = { onOpenTask(item.todo) },
                modifier = Modifier.testTag("pipeline-dock-details"),
            )
            if (MainPipelineDockLogic.isActiveState(summary.state) && catalog.isNotEmpty()) {
                val canSwap = MainPipelineDockLogic.canHotSwap(summary)
                val currentHandle = currentStage?.role?.raw?.let(MainPipelineDockLogic::roleTag).orEmpty()
                val options = remember(catalog, currentHandle) {
                    catalog.entries
                        .filter { it.key != SUPERVISE_ROLE }
                        .sortedBy { it.key }
                }
                if (options.isNotEmpty()) {
                    Box {
                        JChip(
                            text = stringResource(R.string.chat_pipeline_dock_swap),
                            onClick = if (canSwap) ({ swapMenuOpen = true }) else null,
                            muted = !canSwap,
                            modifier = Modifier.testTag("pipeline-dock-swap"),
                        )
                        JMenu(
                            expanded = canSwap && swapMenuOpen,
                            onDismiss = { swapMenuOpen = false },
                            actions = options.map { (id, role) ->
                                val handle = MainPipelineDockLogic.roleTag(id)
                                val name = role.tier.displayName?.trim()?.takeIf(String::isNotEmpty) ?: id
                                JAction(
                                    label = MainPipelineDockLogic.roleTag(name),
                                    enabled = canSwap && !handle.equals(currentHandle, ignoreCase = true),
                                    onClick = {
                                        swapMenuOpen = false
                                        onSwapRole(item.todo, handle)
                                    },
                                )
                            },
                        )
                    }
                }
            }
        }
    }
}

@Composable
private fun PipelineStagePill(
    stage: RolePipelineSummaryStage,
    index: Int,
    summary: RolePipelineSummary,
    stopped: RolePipelineStop?,
) {
    val palette = PersonaTheme.palette
    val isDone = summary.state == RolePipelineState.Completed || stage.done == true || index < summary.current
    val isCurrent = !isDone && (stage.current == true || index == summary.current)
    val dotColor = when {
        isDone -> palette.positive
        isCurrent && (stopped != null || summary.state == RolePipelineState.NeedsUser) -> palette.danger.dot
        isCurrent && (summary.state == RolePipelineState.Rework || stage.sentBack == true) -> palette.caution
        isCurrent -> palette.accent
        else -> palette.line
    }
    val role = stage.role.raw
    val label = stringResource(MainPipelineDockLogic.stageKindRes(stage.kind))
    Row(
        modifier = Modifier
            .clip(CircleShape)
            .background(if (isCurrent) palette.accentSoft else palette.sunken)
            .padding(horizontal = Tokens.Space.s, vertical = Tokens.Space.xs),
        horizontalArrangement = Arrangement.spacedBy(Tokens.Space.xxs),
        verticalAlignment = Alignment.CenterVertically,
    ) {
        Box(Modifier.size(Tokens.Size.dotS).clip(CircleShape).background(dotColor))
        Text(
            text = label,
            style = if (isCurrent) PersonaTheme.type.caption else PersonaTheme.type.micro,
            color = if (isCurrent) palette.ink else palette.ink2,
            maxLines = 1,
        )
        if (isCurrent && role.isNotBlank()) {
            Text(
                text = MainPipelineDockLogic.roleTag(role),
                style = PersonaTheme.type.micro,
                color = palette.ink3,
                maxLines = 1,
            )
        }
    }
}

@Composable
private fun VerifySeatPill(seat: RolePipelineSummarySeat) {
    val palette = PersonaTheme.palette
    val dotColor = when (seat.state) {
        RolePipelineSeatState.Passed -> palette.positive
        RolePipelineSeatState.Changes -> palette.caution
        RolePipelineSeatState.Failed -> palette.danger.dot
        RolePipelineSeatState.Running -> palette.accent
        RolePipelineSeatState.Pending, is RolePipelineSeatState.Unknown -> palette.line
    }
    Row(
        modifier = Modifier
            .clip(RoundedCornerShape(Tokens.Space.s))
            .background(palette.sunken)
            .padding(horizontal = Tokens.Space.s, vertical = Tokens.Space.xxs),
        horizontalArrangement = Arrangement.spacedBy(Tokens.Space.xxs),
        verticalAlignment = Alignment.CenterVertically,
    ) {
        Box(Modifier.size(Tokens.Size.dotS).clip(CircleShape).background(dotColor))
        Text(
            text = MainPipelineDockLogic.roleTag(seat.role.raw),
            style = PersonaTheme.type.micro,
            color = palette.ink,
            maxLines = 1,
        )
        Text(
            text = stringResource(MainPipelineDockLogic.seatStateRes(seat.state)),
            style = PersonaTheme.type.micro,
            color = palette.ink2,
            maxLines = 1,
        )
    }
}
