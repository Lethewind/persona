package persona.feature.agents.taskskernel

import androidx.annotation.StringRes
import java.net.URI
import java.util.Locale
import persona.core.contracts.DecisionReview
import persona.core.contracts.TaskBrief
import persona.core.contracts.TodoAsk
import persona.core.contracts.TodoImage
import persona.core.contracts.api.CoreTaskContent
import persona.core.contracts.api.CoreTaskDetail
import persona.core.contracts.api.CoreTaskDetailRow
import persona.core.contracts.api.CoreTaskLink
import persona.core.contracts.api.CoreTaskLinkRole
import persona.core.contracts.api.CoreTaskStartFailure
import persona.core.contracts.api.HandoffDeliveryStatus
import persona.core.contracts.api.HubCodedFailure
import persona.core.contracts.api.TodoContextHandoff
import persona.core.contracts.generated.TaskExternalRunStatus
import persona.core.contracts.generated.TodoActorKind
import persona.core.contracts.generated.TodoChangeState
import persona.core.contracts.generated.TodoEntryType
import persona.core.contracts.generated.TodoRecap
import persona.core.contracts.generated.TodoResult
import persona.core.contracts.generated.TodoResultKind
import persona.core.contracts.generated.TodoRound
import persona.core.contracts.generated.TodoRoundKind
import persona.core.contracts.generated.TodoTimelineEntry
import persona.core.contracts.safeCausalTraceUrl
import persona.core.designsystem.Status
import persona.core.designsystem.Tone
import persona.core.designsystem.icons.PersonaIcons
import persona.core.designsystem.icons.PhIcon
import persona.core.domain.tasks.StartCause
import persona.core.domain.tasks.StartFailurePlain
import persona.core.domain.tasks.startFailurePlain
import persona.feature.agents.R
import persona.feature.agents.TodoStage

/** Pure display, classification, and validation helpers for decoded [CoreTaskDetail] sections. */
internal object CoreTaskDetailFormat {
    private val HEX = "0123456789ABCDEF".toCharArray()
    private val WHITESPACE = Regex("\\s+")
    private val GITHUB_PR_PATH = Regex("^/([^/]+)/([^/]+)/pull/(\\d+)(?:/.*)?$", RegexOption.IGNORE_CASE)
    private val GITHUB_ISSUE_PATH = Regex("^/([^/]+)/([^/]+)/issues/(\\d+)(?:/.*)?$", RegexOption.IGNORE_CASE)
    private val GITLAB_MR_PATH = Regex("^/(.+?)/(?:-/)?merge_requests/(\\d+)(?:/.*)?$", RegexOption.IGNORE_CASE)
    private val GITLAB_ISSUE_PATH = Regex("^/(.+?)/-/issues/(\\d+)(?:/.*)?$", RegexOption.IGNORE_CASE)
    private val GITLAB_PLAIN_ISSUE_PATH = Regex("^/(.+?)/issues/(\\d+)(?:/.*)?$", RegexOption.IGNORE_CASE)
    private val MANAGED_LINK_KINDS = setOf("personal_todo", "inbox_item", "external_binding")

    /** Ask identifier for `POST /api/v1/tasks/{id}/asks/{ask}/answer` (`todo:decision@<asked_at>`). */
    fun decisionAskId(ask: TodoAsk): String? =
        ask.askedAt.trim().takeIf(String::isNotEmpty)?.let { "todo:decision@$it" }

    /** Review timestamp used for `decision-dismiss` / `decision-undo-dismiss`. */
    fun effectiveReviewAt(decisionReview: DecisionReview?, ask: TodoAsk?): String? =
        decisionReview?.reviewAt?.trim()?.takeIf(String::isNotEmpty)
            ?: ask?.askedAt?.trim()?.takeIf(String::isNotEmpty)

    /** True when an older Hub lacks a write route (plain 404 without domain code, 405, 501, or unsupported fake). */
    fun isUnsupportedRouteError(error: Throwable): Boolean {
        if (error is UnsupportedOperationException) return true
        if (error is HubCodedFailure) {
            return error.status == 405 || error.status == 501 ||
                (error.status == 404 && error.code.isNullOrBlank())
        }
        return false
    }

    /** True when a link is owned by an internal workflow (`taskapp.ManagedLink`) and cannot be deleted via `/links`. */
    fun isManagedLink(link: CoreTaskLink): Boolean {
        val kind = link.kind.trim()
        val ref = link.externalRef?.trim().orEmpty()
        return kind in MANAGED_LINK_KINDS || ref.startsWith("inbox:") || ref.startsWith("binding:")
    }

    /** Structured task link metadata derived from a validated HTTP(S) URL. */
    data class ParsedLinkUrl(
        val kind: String,
        val externalRef: String,
        val role: CoreTaskLinkRole,
        val url: String,
    )

    /** Parses a user-pasted HTTP(S) URL into `TaskLinkInput` defaults, mirroring Web `parseExternalSourceUrl`. */
    fun parseTaskLinkUrl(raw: String): ParsedLinkUrl? {
        val safeUrl = safeExternalUrl(raw) ?: return null
        val uri = runCatching { URI(safeUrl) }.getOrNull() ?: return null
        val host = uri.host?.lowercase(Locale.ROOT)?.takeIf(String::isNotBlank) ?: return null
        val path = uri.rawPath.orEmpty()
        val origin = buildString {
            append(uri.scheme.lowercase(Locale.ROOT))
            append("://")
            append(uri.host)
            if (uri.port != -1) append(':').append(uri.port)
        }
        val isGitHub = host == "github.com" || host.endsWith(".github.com") || "github" in host
        val isGitLab = host == "gitlab.com" || host.endsWith(".gitlab.com") || "gitlab" in host
        val isDoc = host == "notion.so" || host.endsWith(".notion.so") || host.endsWith(".notion.site") ||
            host == "docs.google.com" || "confluence" in host

        GITLAB_MR_PATH.matchEntire(path)?.takeIf { isGitLab || "/merge_requests/" in path }?.let { match ->
            val repo = normalizeRepoPath(match.groupValues[1])
            val number = match.groupValues[2]
            if (repo.isNotEmpty()) {
                return ParsedLinkUrl(
                    kind = "gitlab_mr",
                    externalRef = "$repo!$number",
                    role = CoreTaskLinkRole.Delivery,
                    url = "$origin/$repo/-/merge_requests/$number",
                )
            }
        }
        (GITLAB_ISSUE_PATH.matchEntire(path) ?: if (isGitLab) GITLAB_PLAIN_ISSUE_PATH.matchEntire(path) else null)?.let { match ->
            val repo = normalizeRepoPath(match.groupValues[1])
            val number = match.groupValues[2]
            if (repo.isNotEmpty()) {
                return ParsedLinkUrl(
                    kind = "gitlab_issue",
                    externalRef = "$repo#$number",
                    role = CoreTaskLinkRole.Reference,
                    url = "$origin/$repo/-/issues/$number",
                )
            }
        }
        if (isGitHub) {
            GITHUB_PR_PATH.matchEntire(path)?.let { match ->
                val repo = "${match.groupValues[1]}/${match.groupValues[2]}"
                val number = match.groupValues[3]
                return ParsedLinkUrl(
                    kind = "github_pr",
                    externalRef = "$repo#$number",
                    role = CoreTaskLinkRole.Delivery,
                    url = "$origin/$repo/pull/$number",
                )
            }
            GITHUB_ISSUE_PATH.matchEntire(path)?.let { match ->
                val repo = "${match.groupValues[1]}/${match.groupValues[2]}"
                val number = match.groupValues[3]
                return ParsedLinkUrl(
                    kind = "github_issue",
                    externalRef = "$repo#$number",
                    role = CoreTaskLinkRole.Reference,
                    url = "$origin/$repo/issues/$number",
                )
            }
        }
        return ParsedLinkUrl(
            kind = if (isDoc) "doc" else "web",
            externalRef = safeUrl,
            role = CoreTaskLinkRole.Reference,
            url = safeUrl,
        )
    }

    private fun normalizeRepoPath(raw: String): String =
        raw.trim('/').removeSuffix(".git").removeSuffix(".GIT")

    /** Primary display label for a [CoreTaskLink]. */
    fun linkPrimaryText(link: CoreTaskLink): String =
        link.label?.trim()?.takeIf(String::isNotEmpty)
            ?: link.externalRef?.trim()?.takeIf(String::isNotEmpty)
            ?: link.url?.trim()?.takeIf(String::isNotEmpty)
            ?: link.kind

    fun linkIcon(kind: String): PhIcon = when (kind.lowercase(Locale.ROOT)) {
        "github_pr", "gitlab_mr", "pr", "pull_request", "mr", "merge_request" -> PersonaIcons.pullRequest
        "doc", "lark_doc" -> PersonaIcons.document
        else -> PersonaIcons.link
    }

    @StringRes
    fun linkKindLabelRes(kind: String): Int? = when (kind.lowercase(Locale.ROOT)) {
        "github_pr", "pr", "pull_request" -> R.string.agents_tasks_kernel_link_kind_pr
        "gitlab_mr", "mr", "merge_request" -> R.string.agents_tasks_kernel_link_kind_mr
        "github_issue", "gitlab_issue", "issue" -> R.string.agents_tasks_kernel_link_kind_issue
        "doc", "lark_doc" -> R.string.agents_tasks_kernel_link_kind_doc
        "web" -> R.string.agents_tasks_kernel_link_kind_web
        "inbox_item" -> R.string.agents_tasks_kernel_link_kind_inbox
        else -> null
    }

    @StringRes
    fun linkRoleLabelRes(role: String): Int = when (role.lowercase(Locale.ROOT)) {
        "delivery" -> R.string.agents_tasks_kernel_link_role_delivery
        "context" -> R.string.agents_tasks_kernel_link_role_context
        else -> R.string.agents_tasks_kernel_link_role_reference
    }

    /** Known lifecycle stage shown by `TodoStageBar`; null for general work or unknown values. */
    fun visibleStage(stage: String?, stageKind: String?): TodoStage? {
        if (stageKind == "general") return null
        return TodoStage.of(stage)
    }

    /** True when the task has an active start failure to surface in `CoreTaskStartFailureCard`. */
    fun hasStartFailure(
        content: CoreTaskContent,
        terminal: Boolean,
        failedStartSuperseded: Boolean? = null,
    ): Boolean =
        !terminal && failedStartSuperseded != true && (!content.startError.isNullOrBlank() || content.startFailure != null)

    /** FailTodo's cached detail timestamp is not completion for either an initial or follow-up start failure. */
    fun effectiveDoneAt(task: CoreTaskDetailRow): String? {
        val stored = task.summary.doneAt ?: task.content.doneAt
        if (TasksKernelFormat.isTerminal(task.summary)) return stored
        return if (hasStartFailure(task.content, terminal = false, task.summary.failedStartSuperseded)) null else stored
    }

    /** True when a coded sign-out refusal was resolved and the hub now permits retrying. */
    fun isSignedInAgain(failure: CoreTaskStartFailure?): Boolean =
        failure?.retry == true &&
            (failure.code == "claude_not_logged_in" || failure.code == "codex_not_logged_in")

    /** Human-readable agent name for sign-out codes. */
    fun signedOutAgentName(code: String?): String =
        if (code == "codex_not_logged_in") "Codex" else "Claude Code"

    /** Deduplicated, non-blank alternative launchers suggested by the hub (`retry_with`). */
    fun retryLaunchers(retryWith: List<String>): List<String> =
        retryWith.map(String::trim).filter(String::isNotEmpty).distinct()

    /** Whether a plain retry button should be offered on the start failure diagnostic card. */
    fun canPlainRetry(failure: CoreTaskStartFailure?): Boolean = failure?.retry ?: true

    @StringRes
    fun startCauseLabelRes(cause: StartCause): Int = when (cause) {
        StartCause.ConnectionLost -> R.string.agents_tasks_kernel_start_cause_connection_lost
        StartCause.Offline -> R.string.agents_tasks_kernel_start_cause_offline
        StartCause.TimedOut -> R.string.agents_tasks_kernel_start_cause_timed_out
        StartCause.NotAllowed -> R.string.agents_tasks_kernel_start_cause_not_allowed
        StartCause.NeedsUpdate -> R.string.agents_tasks_kernel_start_cause_needs_update
        StartCause.PermissionChanged -> R.string.agents_tasks_kernel_start_cause_permission_changed
    }

    /** Classifies raw `startError` text via shared domain `startFailurePlain`. */
    fun plainStartError(raw: String?): StartFailurePlain = startFailurePlain(raw.orEmpty())

    /** True when `brief.goal` duplicates the task title after whitespace and case normalization. */
    fun isRedundantBriefGoal(goal: String?, title: String): Boolean {
        val g = goal?.trim().orEmpty().replace(WHITESPACE, " ").lowercase(Locale.ROOT)
        val t = title.trim().replace(WHITESPACE, " ").lowercase(Locale.ROOT)
        return g.isEmpty() || g == t
    }

    /** Normalized view of non-empty [TaskBrief] fields for rendering; null when nothing displayable exists. */
    data class BriefView(
        val goal: String?,
        val expectMinutes: Int?,
        val reconstructed: Boolean,
        val requestText: String?,
        val requestAt: String?,
        val reason: String?,
        val constraints: List<String>,
        val handover: String?,
        val fallbackCriteria: List<String>,
    )

    fun briefView(brief: TaskBrief?, taskTitle: String, hasDetailCriteria: Boolean): BriefView? {
        if (brief == null) return null
        val goal = brief.goalText.takeIf { !isRedundantBriefGoal(it, taskTitle) }
        val expectMinutes = brief.expect.takeIf { it > 0 }
        val reconstructed = brief.reconstructed == true
        val requestText = brief.request?.text?.trim()?.takeIf(String::isNotEmpty)
        val requestAt = brief.request?.at?.trim()?.takeIf(String::isNotEmpty)
        val reason = brief.reason?.trim()?.takeIf(String::isNotEmpty)
            ?: brief.triggerTitle?.trim()?.takeIf(String::isNotEmpty)
        val constraints = brief.bounds.map(String::trim).filter(String::isNotEmpty)
        val handover = brief.handover?.trim()?.takeIf(String::isNotEmpty)
        val fallbackCriteria = if (hasDetailCriteria) {
            emptyList()
        } else {
            brief.criteriaNow.map(String::trim).filter(String::isNotEmpty)
        }
        val hasContent = goal != null ||
            expectMinutes != null ||
            requestText != null ||
            reason != null ||
            constraints.isNotEmpty() ||
            handover != null ||
            fallbackCriteria.isNotEmpty()
        if (!hasContent) return null
        return BriefView(
            goal = goal,
            expectMinutes = expectMinutes,
            reconstructed = reconstructed,
            requestText = requestText,
            requestAt = requestAt,
            reason = reason,
            constraints = constraints,
            handover = handover,
            fallbackCriteria = fallbackCriteria,
        )
    }

    /** True when [recap] carries at least one positive entry count or a valid `since` timestamp. */
    fun hasRecapContent(recap: TodoRecap?): Boolean {
        if (recap == null) return false
        return recap.counts.values.any { it > 0 } || recap.since.isNotBlank()
    }

    /** Positive recap counts ordered stably by count descending then key ascending. */
    fun sortedRecapCounts(recap: TodoRecap): List<Pair<TodoEntryType, Int>> =
        recap.counts.entries
            .filter { it.value > 0 }
            .sortedWith(compareByDescending<Map.Entry<String, Int>> { it.value }.thenBy { it.key })
            .map { (key, count) -> TodoEntryType.of(key) to count }

    fun resultIcon(kind: String): PhIcon = when (kind) {
        TodoResultKind.CHANGE -> PersonaIcons.pullRequest
        TodoResultKind.DEPLOY -> PersonaIcons.servedPage
        TodoResultKind.REPORT -> PersonaIcons.document
        TodoResultKind.DOC -> PersonaIcons.fileText
        TodoResultKind.FILE -> PersonaIcons.file
        TodoResultKind.LINK -> PersonaIcons.link
        TodoResultKind.BOOKING -> PersonaIcons.calendarView
        else -> PersonaIcons.success
    }

    @StringRes
    fun resultKindLabelRes(kind: String): Int = when (kind) {
        TodoResultKind.CHANGE -> R.string.agents_tasks_kernel_result_kind_change
        TodoResultKind.DEPLOY -> R.string.agents_tasks_kernel_result_kind_deploy
        TodoResultKind.REPORT -> R.string.agents_tasks_kernel_result_kind_report
        TodoResultKind.DOC -> R.string.agents_tasks_kernel_result_kind_doc
        TodoResultKind.FILE -> R.string.agents_tasks_kernel_result_kind_file
        TodoResultKind.LINK -> R.string.agents_tasks_kernel_result_kind_link
        TodoResultKind.BOOKING -> R.string.agents_tasks_kernel_result_kind_booking
        else -> R.string.agents_tasks_kernel_result_kind_other
    }

    @StringRes
    fun changeStateLabelRes(state: String?): Int? = when (state) {
        TodoChangeState.OPEN -> R.string.agents_tasks_kernel_change_state_open
        TodoChangeState.DRAFT -> R.string.agents_tasks_kernel_change_state_draft
        TodoChangeState.MERGED -> R.string.agents_tasks_kernel_change_state_merged
        TodoChangeState.CLOSED -> R.string.agents_tasks_kernel_change_state_closed
        else -> null
    }

    fun changeStateTone(state: String?): Tone = when (state) {
        TodoChangeState.MERGED -> Tone.Positive
        TodoChangeState.OPEN -> Tone.Caution
        else -> Tone.Neutral
    }

    /** Safe external HTTP(S) URL for deliverables and external runs, rejecting userinfo and bad schemes. */
    fun safeExternalUrl(raw: String?): String? = safeCausalTraceUrl(raw)

    /** Primary display title for a [TodoResult]; falls back to PR label when `text` is absent on a code change. */
    fun resultPrimaryText(result: TodoResult): String? {
        result.text?.trim()?.takeIf(String::isNotEmpty)?.let { return it }
        if (result.kind == TodoResultKind.CHANGE) {
            val safe = safeExternalUrl(result.url)
            if (safe != null) return TasksKernelFormat.pullRequestLabel(safe)
        }
        return null
    }

    @StringRes
    fun roundKindLabelRes(kind: String): Int? = when (kind) {
        TodoRoundKind.START -> R.string.agents_tasks_kernel_round_kind_start
        TodoRoundKind.OWNER -> R.string.agents_tasks_kernel_round_kind_owner
        TodoRoundKind.BACKGROUND -> R.string.agents_tasks_kernel_round_kind_background
        else -> null
    }

    @StringRes
    fun entryTypeLabelRes(type: TodoEntryType): Int = when (type) {
        TodoEntryType.Instruction -> R.string.agents_tasks_kernel_round_entry_instruction
        TodoEntryType.Answer -> R.string.agents_tasks_kernel_round_entry_answer
        TodoEntryType.Relay -> R.string.agents_tasks_kernel_round_entry_relay
        TodoEntryType.Run -> R.string.agents_tasks_kernel_round_entry_run
        TodoEntryType.RunStarted -> R.string.agents_tasks_kernel_round_entry_run_started
        TodoEntryType.RunEnded -> R.string.agents_tasks_kernel_round_entry_run_ended
        TodoEntryType.RunFailed -> R.string.agents_tasks_kernel_round_entry_run_failed
        TodoEntryType.Interrupted -> R.string.agents_tasks_kernel_round_entry_interrupted
        TodoEntryType.Ask -> R.string.agents_tasks_kernel_round_entry_ask
        TodoEntryType.Decision -> R.string.agents_tasks_kernel_round_entry_decision
        TodoEntryType.Result -> R.string.agents_tasks_kernel_round_entry_result
        TodoEntryType.Closed -> R.string.agents_tasks_kernel_round_entry_closed
        TodoEntryType.Scope -> R.string.agents_tasks_kernel_round_entry_scope
        TodoEntryType.Review -> R.string.agents_tasks_kernel_round_entry_review
        TodoEntryType.Parked -> R.string.agents_tasks_kernel_round_entry_parked
        TodoEntryType.Report -> R.string.agents_tasks_kernel_round_entry_report
        TodoEntryType.Overdue -> R.string.agents_tasks_kernel_round_entry_overdue
        is TodoEntryType.Unknown -> R.string.agents_tasks_kernel_round_entry_other
    }

    @StringRes
    fun actorKindLabelRes(kind: String): Int? = when (kind) {
        TodoActorKind.OWNER -> R.string.agents_tasks_kernel_actor_owner
        TodoActorKind.PERSONA -> R.string.agents_tasks_kernel_actor_persona
        TodoActorKind.LEAD -> R.string.agents_tasks_kernel_actor_lead
        TodoActorKind.RUN -> R.string.agents_tasks_kernel_actor_run
        TodoActorKind.HUB -> R.string.agents_tasks_kernel_actor_hub
        TodoActorKind.EXTENSION -> R.string.agents_tasks_kernel_actor_extension
        else -> null
    }

    /** Primary human-readable summary line for a [TodoTimelineEntry]. */
    fun entryBodyText(entry: TodoTimelineEntry): String? {
        val parts = listOfNotNull(
            entry.question?.trim()?.takeIf(String::isNotEmpty),
            entry.text?.trim()?.takeIf(String::isNotEmpty),
            entry.choice?.trim()?.takeIf { it.isNotEmpty() && it != entry.text?.trim() },
            entry.reason?.trim()?.takeIf(String::isNotEmpty),
        )
        if (parts.isNotEmpty()) return parts.joinToString("\n")
        return entry.run?.title?.trim()?.takeIf(String::isNotEmpty)
    }

    /** Total number of entries inside a round (including its header if present). */
    fun roundItemCount(round: TodoRound): Int =
        round.entries.size + if (round.header != null) 1 else 0

    @StringRes
    fun decisionSourceLabelRes(source: String): Int = when (source) {
        "card" -> R.string.agents_tasks_kernel_decision_source_card
        "outcome" -> R.string.agents_tasks_kernel_decision_source_outcome
        "agent" -> R.string.agents_tasks_kernel_decision_source_agent
        "thread" -> R.string.agents_tasks_kernel_decision_source_thread
        else -> R.string.agents_tasks_kernel_decision_source_manual
    }

    @StringRes
    fun externalRunStatusLabelRes(status: TaskExternalRunStatus): Int = when (status) {
        TaskExternalRunStatus.Running -> R.string.agents_tasks_kernel_external_run_running
        TaskExternalRunStatus.Waiting -> R.string.agents_tasks_kernel_external_run_waiting
        TaskExternalRunStatus.Done -> R.string.agents_tasks_kernel_external_run_done
        TaskExternalRunStatus.Failed -> R.string.agents_tasks_kernel_external_run_failed
        TaskExternalRunStatus.Cancelled -> R.string.agents_tasks_kernel_external_run_cancelled
        is TaskExternalRunStatus.Unknown -> R.string.agents_tasks_kernel_external_run_unknown
    }

    fun externalRunStatusTone(status: TaskExternalRunStatus): Status? = when (status) {
        TaskExternalRunStatus.Running -> Status.Working
        TaskExternalRunStatus.Waiting -> Status.Waiting
        TaskExternalRunStatus.Failed -> Status.Error
        TaskExternalRunStatus.Cancelled -> Status.Offline
        TaskExternalRunStatus.Done, is TaskExternalRunStatus.Unknown -> null
    }

    @StringRes
    fun handoffStatusLabelRes(status: HandoffDeliveryStatus): Int = when (status) {
        HandoffDeliveryStatus.Pending -> R.string.agents_tasks_kernel_handoff_status_pending
        HandoffDeliveryStatus.Accepted -> R.string.agents_tasks_kernel_handoff_status_accepted
        HandoffDeliveryStatus.Rejected -> R.string.agents_tasks_kernel_handoff_status_rejected
        HandoffDeliveryStatus.Unknown -> R.string.agents_tasks_kernel_handoff_status_unknown
    }

    /** Formats a handoff's source → target transition label, omitting empty endpoints. */
    fun handoffRouteLabel(handoff: TodoContextHandoff): String? {
        val from = listOfNotNull(
            handoff.sourceTier?.trim()?.removePrefix("@")?.takeIf(String::isNotEmpty),
            handoff.sourceModel?.trim()?.takeIf(String::isNotEmpty),
        ).joinToString(" · ").takeIf(String::isNotEmpty)
        val to = listOfNotNull(
            handoff.targetTier?.trim()?.removePrefix("@")?.takeIf(String::isNotEmpty),
            handoff.targetModel?.trim()?.takeIf(String::isNotEmpty),
        ).joinToString(" · ").takeIf(String::isNotEmpty)
        return when {
            from != null && to != null -> "$from → $to"
            to != null -> to
            from != null -> from
            else -> null
        }
    }

    /**
     * Validates a Core Task private image path, matching Web `taskImagePath` (`web/src/features/tasks/api.ts`)
     * while accepting legacy `/api/v1/todos/{id}/images/{imageId}` paths and blank URLs.
     * Rejects external URLs, unexpected paths, and empty IDs.
     */
    fun validTaskImagePath(taskId: String, image: TodoImage): String? {
        if (taskId.isBlank() || image.id.isBlank()) return null
        val encodedTask = encodePathSegment(taskId)
        val encodedImage = encodePathSegment(image.id)
        val expectedTasks = "/api/v1/tasks/$encodedTask/images/$encodedImage"
        val expectedTodos = "/api/v1/todos/$encodedTask/images/$encodedImage"
        val raw = image.url.trim()
        if (raw.isEmpty()) return expectedTasks
        val bare = raw.substringBefore('?')
        return if (bare == expectedTasks || bare == expectedTodos) bare else null
    }

    private fun encodePathSegment(raw: String): String {
        val bytes = raw.toByteArray(Charsets.UTF_8)
        val sb = StringBuilder(bytes.size)
        for (byte in bytes) {
            val c = byte.toInt() and 0xFF
            val unreserved = (c in 'A'.code..'Z'.code) ||
                (c in 'a'.code..'z'.code) ||
                (c in '0'.code..'9'.code) ||
                c == '-'.code || c == '_'.code || c == '.'.code || c == '~'.code
            if (unreserved) {
                sb.append(c.toChar())
            } else {
                sb.append('%')
                sb.append(HEX[c ushr 4])
                sb.append(HEX[c and 0x0F])
            }
        }
        return sb.toString()
    }
}
