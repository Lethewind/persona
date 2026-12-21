package persona.feature.chat

import androidx.compose.foundation.layout.Arrangement
import androidx.compose.foundation.layout.Column
import androidx.compose.foundation.layout.fillMaxWidth
import androidx.compose.material3.Text
import androidx.compose.runtime.Composable
import androidx.compose.runtime.LaunchedEffect
import androidx.compose.runtime.Stable
import androidx.compose.runtime.getValue
import androidx.compose.runtime.mutableIntStateOf
import androidx.compose.runtime.mutableStateMapOf
import androidx.compose.runtime.mutableStateOf
import androidx.compose.runtime.remember
import androidx.compose.runtime.setValue
import androidx.compose.ui.Modifier
import androidx.compose.ui.platform.testTag
import androidx.compose.ui.res.stringResource
import kotlinx.coroutines.CancellationException
import persona.core.contracts.generated.PlanPermissionReview
import persona.core.contracts.PlanTask
import persona.core.contracts.generated.TaskPermissionPreview
import persona.core.contracts.TaskPlan
import persona.core.designsystem.ExecutionPermissionBox
import persona.core.designsystem.ExecutionPermissionChoice
import persona.core.designsystem.JLoading
import persona.core.designsystem.JNotice
import persona.core.designsystem.PersonaTheme
import persona.core.designsystem.Status
import persona.core.designsystem.Tokens
import persona.core.designsystem.formatExecutionRuntimeLine
import persona.core.domain.tasks.isPermissionPreviewChanged

/**
 * Coordinates permission preview, one-time mode overrides, partial starts, and stale 409 notices for one [TaskPlan].
 */
@Stable
internal class PlanPermissionController(
    val plan: TaskPlan,
    val host: AssistantTaskHost,
) {
    val enabled: Boolean get() = host.tasks.supportsPlanPermissionPreview && plan.isPendingStart
    var review by mutableStateOf<PlanPermissionReview?>(null)
        private set
    var loading by mutableStateOf(false)
        private set
    var loadError by mutableStateOf(false)
        private set
    var changedNotice by mutableStateOf(false)
    var edits by mutableStateOf<List<PlanTask>?>(null)
        private set
    private var reloadTick by mutableIntStateOf(0)
    private val overrides = mutableStateMapOf<Int, String>()

    val key: Any get() = Triple(plan.id, plan.state, reloadTick)

    fun isTaskPending(index: Int): Boolean {
        val task = plan.tasks.getOrNull(index) ?: return false
        return if (plan.state == "open") true else task.permissionDeferred == true && task.todoId.isNullOrBlank()
    }

    fun overrideFor(index: Int): String? = overrides[index]

    fun selectMode(index: Int, mode: String?) {
        if (!isTaskPending(index)) return
        val normalized = mode?.trim()?.takeIf(String::isNotBlank)
        val original = plan.tasks.getOrNull(index) ?: return
        val nextList = (edits ?: plan.tasks).mapIndexed { idx, task ->
            if (idx == index) task.copy(permission = normalized ?: original.permission) else task
        }
        val changed = nextList.indices.any { idx ->
            nextList[idx].permission != plan.tasks[idx].permission || nextList[idx] != plan.tasks[idx]
        }
        if (normalized == null) overrides.remove(index) else overrides[index] = normalized
        edits = if (changed) nextList else null
        changedNotice = false
        reloadTick++
    }

    fun previewFor(index: Int): TaskPermissionPreview? {
        if (!isTaskPending(index)) return null
        val item = review?.permissions?.getOrNull(index) ?: return null
        return item.takeIf { it.revision.isNotBlank() || !it.reason.isNullOrBlank() || it.effective.isNotBlank() }
    }

    fun choiceFor(index: Int): ExecutionPermissionChoice? {
        val preview = previewFor(index) ?: return null
        return ExecutionPermissionChoice(
            effectiveMode = preview.effective,
            source = preview.source,
            roleLabel = preview.role?.takeIf(String::isNotBlank) ?: preview.roleId?.takeIf(String::isNotBlank),
            runtimeLine = formatExecutionRuntimeLine(
                machineName = preview.machine.takeIf(String::isNotBlank)?.let(host.machineName),
                host = preview.host,
                agent = preview.agent,
                launcher = preview.launcher,
            ),
            workspace = preview.workspace.takeIf(String::isNotBlank),
            allowedModes = preview.allowedModes,
            reason = preview.reason,
            overrideMode = null,
            revision = preview.revision,
        )
    }

    /** Ready and blocked counts reflecting any user-chosen one-time fallback override. */
    val counts: Pair<Int, Int>
        get() {
            var ready = 0
            var blocked = 0
            plan.tasks.indices.forEach { idx ->
                val choice = choiceFor(idx) ?: return@forEach
                if (choice.isBlocked) blocked++ else ready++
            }
            return ready to blocked
        }

    /** Effective edits carrying any user-selected mode edits sent to preview and start. */
    fun effectiveEdits(): List<PlanTask>? = edits

    /** Exact hub-returned preview snapshot sent as `permissions` to `POST /api/v1/task-plans/{id}/permission-start`. */
    fun snapshotForStart(): List<TaskPermissionPreview> = review?.permissions.orEmpty()

    fun applyEdits(nextEdits: List<PlanTask>) {
        edits = nextEdits
        overrides.clear()
        changedNotice = false
        reloadTick++
    }

    fun recheck() {
        edits = null
        changedNotice = false
        overrides.clear()
        reloadTick++
    }

    suspend fun loadPreview() {
        if (!enabled) return
        loading = true
        loadError = false
        try {
            val loaded = host.tasks.previewPlanPermissions(plan, edits, host.manager)
            review = loaded
        } catch (cancelled: CancellationException) {
            throw cancelled
        } catch (_: Throwable) {
            review = null
            loadError = true
        } finally {
            loading = false
        }
    }

    fun start(remember: Boolean, startReadyOnly: Boolean, overrideEdits: List<PlanTask>? = null) {
        if (!enabled) {
            host.tasks.startPlan(plan, remember, host.onError, overrideEdits ?: edits, host.manager)
            return
        }
        if (loading) return
        val currentReview = review ?: return
        val effectiveTaskEdits = overrideEdits ?: edits
        changedNotice = false
        host.tasks.startPlanWithPermissions(
            plan = plan,
            remember = remember,
            onError = { err ->
                if (isPermissionPreviewChanged(err)) {
                    recheck()
                    changedNotice = true
                } else {
                    host.onError(err)
                }
            },
            edits = effectiveTaskEdits,
            permissions = currentReview.permissions,
            startReadyOnly = startReadyOnly,
            manager = host.manager,
        )
    }
}

@Composable
internal fun rememberPlanPermissionController(plan: TaskPlan, host: AssistantTaskHost): PlanPermissionController {
    val controller = remember(plan.id, plan.state, plan.tasks, host.tasks.supportsPlanPermissionPreview) {
        PlanPermissionController(plan, host)
    }
    LaunchedEffect(controller, controller.key) {
        if (controller.enabled) controller.loadPreview()
    }
    return controller
}

/** Status banner above the plan tasks when preview is loading, failed, or invalidated by a 409 conflict. */
@Composable
internal fun PlanPermissionBanner(controller: PlanPermissionController) {
    if (!controller.enabled) return
    val retryLabel = stringResource(R.string.chat_plan_perm_retry)
    Column(verticalArrangement = Arrangement.spacedBy(Tokens.Space.xs)) {
        if (controller.plan.hasDeferredTasks) {
            val startedCount = controller.plan.tasks.count { !it.todoId.isNullOrBlank() }
            val deferredCount = controller.plan.pendingTaskCount
            Text(
                stringResource(R.string.chat_plan_perm_partial_summary, startedCount, deferredCount),
                style = PersonaTheme.type.caption,
                color = PersonaTheme.palette.ink2,
                modifier = Modifier.testTag("plan-perm-partial-summary"),
            )
        }
        if (controller.changedNotice) {
            JNotice(
                stringResource(R.string.chat_plan_perm_changed),
                status = Status.NeedsYou,
                actionLabel = retryLabel,
                onAction = controller::recheck,
                modifier = Modifier.testTag("plan-perm-changed"),
            )
        } else if (controller.loading) {
            JLoading(text = stringResource(R.string.chat_plan_perm_checking))
        } else if (controller.loadError) {
            JNotice(
                stringResource(R.string.chat_plan_perm_failed),
                status = Status.NeedsYou,
                actionLabel = retryLabel,
                onAction = controller::recheck,
                modifier = Modifier.testTag("plan-perm-error"),
            )
        }
    }
}

/** Renders the per-task permission confirmation box inside a plan card when preview data is ready. */
@Composable
internal fun PlanTaskPermissionSection(
    controller: PlanPermissionController,
    index: Int,
    enabled: Boolean,
) {
    val choice = controller.choiceFor(index) ?: return
    ExecutionPermissionBox(
        choice = choice,
        enabled = enabled,
        onSelectMode = { mode -> controller.selectMode(index, mode) },
        modifier = Modifier.fillMaxWidth(),
        testTagPrefix = "plan-task-perm-$index",
    )
}
