package persona.spacepro.state

import java.time.Instant
import persona.core.contracts.ExternalWatch
import persona.core.contracts.ExternalWatchAction
import persona.core.contracts.ExternalWatchCounts
import persona.core.contracts.ExternalWatchStatus
import persona.core.contracts.api.AssistantRefused
import persona.core.contracts.api.CronPreview
import persona.core.contracts.api.ExternalWatchAlreadyCompletedException
import persona.core.contracts.api.ExternalWatchNotFoundException
import persona.core.contracts.api.ExternalWatchesForbiddenException
import persona.core.contracts.api.ExternalWatchesUnsupportedException
import persona.core.contracts.api.Run
import persona.core.contracts.api.ScheduleSkipConflictException
import persona.core.contracts.api.ScheduleSkipUnsupportedException
import persona.core.contracts.api.ScheduleTags
import persona.core.contracts.api.ScheduledTask
import persona.core.contracts.api.StartGrant
import persona.core.contracts.api.TaskStateNote
import persona.core.hub.HubFailure

enum class SpatialAssistantRoutinesTab {
    Routines,
    Runs,
    Watches,
}

enum class SpatialWatchFilter {
    All,
    Active,
    Paused,
    Completed,
}

enum class SpatialAssistantRoutinesNoticeKind {
    TaskCreated,
    TaskUpdated,
    TaskToggled,
    TaskDeleted,
    TaskRunStarted,
    TaskFreshArmed,
    TaskSkipNextSet,
    TaskSkipNextCleared,
    TaskStartGrantRevoked,
    WatchPaused,
    WatchResumed,
    WatchDeleted,
}

enum class SpatialAssistantRoutinesErrorKind {
    InvalidTitle,
    InvalidPrompt,
    InvalidSchedule,
    InvalidTags,
    StateNoteTooLong,
    SkipUnsupported,
    SkipConflict,
    WatchesUnsupported,
    WatchesForbidden,
    WatchAlreadyCompleted,
    WatchNotFound,
    NotFound,
    Forbidden,
    Refused,
    Unsupported,
    Failed,
}

data class SpatialCronPreviewState(
    val expression: String = "",
    val loading: Boolean = false,
    val preview: CronPreview? = null,
    val errorDetail: String? = null,
)

data class SpatialAssistantRoutinesState(
    val hubGeneration: Long = 0L,
    val loadedManager: String? = null,
    val loading: Boolean = false,
    val loaded: Boolean = false,
    val busy: Boolean = false,
    val tasks: List<ScheduledTask> = emptyList(),
    val tasksSupported: Boolean = true,
    val selectedTagFilter: String? = null,
    val runs: List<Run> = emptyList(),
    val runsSupported: Boolean = true,
    val watches: List<ExternalWatch> = emptyList(),
    val watchCounts: ExternalWatchCounts = ExternalWatchCounts(),
    val watchesSupported: Boolean = true,
    val watchesForbidden: Boolean = false,
    val cronPreview: SpatialCronPreviewState = SpatialCronPreviewState(),
    val feedbackKind: SpatialAssistantRoutinesNoticeKind? = null,
    val feedbackErrorKind: SpatialAssistantRoutinesErrorKind? = null,
    val feedbackDetail: String? = null,
    val feedbackNonce: Long = 0L,
)

data class SpatialRoutineDraft(
    val title: String = "",
    val prompt: String = "",
    val repeats: String = ScheduledTask.DAILY,
    val timeText: String = "09:00",
    val weekdays: List<Int> = emptyList(),
    val everyMinutesText: String = "60",
    val cronText: String = "",
    val onceAtText: String = "",
    val tagsText: String = "",
    val enabled: Boolean = true,
    val freshEachRun: Boolean = false,
    val stateText: String? = null,
)

sealed interface RoutineDraftValidation {
    data class Valid(val task: ScheduledTask) : RoutineDraftValidation
    data class Invalid(val error: SpatialAssistantRoutinesErrorKind) : RoutineDraftValidation
}

internal data class SpatialAssistantRoutinesDemoCopy(
    val task1Title: String = "Morning Spatial Briefing",
    val task1Prompt: String = "Summarize overnight blockers, unread priority items, and today's calendar focus.",
    val task1StateNote: String = "Last briefing highlighted 2 open PRs and headset QA pass.",
    val task1TagDaily: String = "daily",
    val task1TagBrief: String = "briefing",
    val task2Title: String = "PR Triage Pulse",
    val task2Prompt: String = "Check open Space Pro pull requests for failing checks or new review comments.",
    val task2TagDev: String = "engineering",
    val task3Title: String = "Weekly Architecture Digest",
    val task3Prompt: String = "Compile key design changes and merged waves from the past 7 days.",
    val task3CronText: String = "Every Sunday at 18:00",
    val run1Summary: String = "Delivered morning summary with zero urgent escalations.",
    val run3Error: String = "Target computer was offline during scheduled window.",
    val watch1Title: String = "Release Gate Alerts",
    val watch1Source: String = "GitHub",
    val watch1Detail: String = "nwverse/persona",
    val watch1Match: String = "CI failures or urgent mentions on release PRs",
    val watch1ActionLabel: String = "Wake assistant",
    val watch1Lifecycle: String = "Repeating",
    val watch1Status: String = "Active",
    val watch2Title: String = "Design Review Invites",
    val watch2Source: String = "Feishu",
    val watch2Detail: String = "Spatial UX",
    val watch2Match: String = "Messages mentioning headset mockup or review",
    val watch2ActionLabel: String = "Notify",
    val watch2Lifecycle: String = "Repeating",
    val watch2Status: String = "Paused",
    val watch3Title: String = "SDK 6.4 Release Note",
    val watch3Source: String = "Web Feed",
    val watch3Detail: String = "PICO Developer",
    val watch3Match: String = "First announcement matching SDK 6.4",
    val watch3ActionLabel: String = "Notify",
    val watch3Lifecycle: String = "One-shot",
    val watch3Status: String = "Completed",
)

/**
 * Pure Kotlin validation, canonical domain delegation (`ScheduledTask`, `ScheduleTags`,
 * `ScheduledRunPhase`, `ExternalWatch`), error classification, and Demo seeding for Wave 42.
 */
object SpatialAssistantRoutinesModel {
    const val MAX_TITLE_CHARS: Int = 120
    const val MAX_PROMPT_CHARS: Int = 16_000
    const val MIN_INTERVAL_MINUTES: Int = 5
    const val MAX_INTERVAL_MINUTES: Int = 10_080
    const val MAX_CRON_CHARS: Int = 120
    private const val MAX_DETAIL_CHARS: Int = 180

    private val DAILY_TIME_REGEX = Regex("^([0-9]|0[0-9]|1[0-9]|2[0-3]):[0-5][0-9]$")
    private val CRON_ALIASES = setOf("@yearly", "@annually", "@monthly", "@weekly", "@daily", "@midnight", "@hourly")
    private val REDACT_AUTH_REGEX = Regex(
        pattern = "(?i)(bearer\\s+[a-z0-9._~+/=-]+|token\\s*[=:]\\s*[^\\s,;]+|authorization\\s*[:=]\\s*[^\\s,;]+)",
    )

    fun normalizeManager(raw: String?): String? =
        raw?.trim()?.takeIf { it.isNotEmpty() && !it.equals("assistant", ignoreCase = true) }

    fun normalizeEntityId(raw: String): String? {
        val trimmed = raw.trim()
        if (trimmed.isEmpty() || trimmed == "." || trimmed == ".." || '/' in trimmed || '\\' in trimmed) return null
        return trimmed
    }

    /** Splits comma or newline separated raw tag input and normalizes via canonical [ScheduleTags]. */
    fun parseRawTags(raw: String): List<String> =
        raw.split(',', '\n', '，')
            .map(ScheduleTags::trim)
            .filter(String::isNotEmpty)

    fun isValidCronExpression(raw: String): Boolean {
        val trimmed = raw.trim()
        if (trimmed.isEmpty() || trimmed.length > MAX_CRON_CHARS) return false
        if (trimmed.startsWith("@")) return trimmed.lowercase() in CRON_ALIASES
        val fields = trimmed.split(Regex("\\s+"))
        return fields.size == 5 && fields.all { it.isNotEmpty() }
    }

    /**
     * Validates a routine create or edit draft and produces a wire-ready [ScheduledTask]
     * preserving untouched server fields on [existing] and respecting [hubFeatures] gating.
     */
    fun validateDraft(
        existing: ScheduledTask?,
        draft: SpatialRoutineDraft,
        hubFeatures: Set<String> = emptySet(),
        demoMode: Boolean = false,
    ): RoutineDraftValidation {
        val title = draft.title.trim()
        if (title.isEmpty() || title.length > MAX_TITLE_CHARS) {
            return RoutineDraftValidation.Invalid(SpatialAssistantRoutinesErrorKind.InvalidTitle)
        }
        val prompt = draft.prompt.trim()
        if (prompt.isEmpty() || prompt.length > MAX_PROMPT_CHARS) {
            return RoutineDraftValidation.Invalid(SpatialAssistantRoutinesErrorKind.InvalidPrompt)
        }
        val rawTags = parseRawTags(draft.tagsText)
        if (ScheduleTags.problem(rawTags) != null) {
            return RoutineDraftValidation.Invalid(SpatialAssistantRoutinesErrorKind.InvalidTags)
        }
        val normalizedTags = ScheduleTags.normalize(rawTags)

        val repeats = draft.repeats.trim().lowercase()
        val wasCron = existing != null && (existing.repeats == ScheduledTask.CRON || !existing.cron.isNullOrBlank())
        var time: String? = null
        var weekdays: List<Int> = emptyList()
        var everyMinutes = 0
        // Server keepLegacyCronRule restores the old cron schedule when an existing cron task is PUT without `"cron"`.
        // Emit explicit `""` when converting away from cron so the server clears it cleanly.
        var cron: String? = if (wasCron && repeats != ScheduledTask.CRON) "" else null
        var at: String? = null

        when (repeats) {
            ScheduledTask.DAILY -> {
                val cleanTime = draft.timeText.trim()
                if (!DAILY_TIME_REGEX.matches(cleanTime)) {
                    return RoutineDraftValidation.Invalid(SpatialAssistantRoutinesErrorKind.InvalidSchedule)
                }
                val colonIndex = cleanTime.indexOf(':')
                time = if (colonIndex == 1) "0$cleanTime" else cleanTime
                weekdays = draft.weekdays.filter { it in 1..7 }.distinct().sorted()
            }
            ScheduledTask.INTERVAL -> {
                val parsed = draft.everyMinutesText.trim().toIntOrNull()
                    ?: return RoutineDraftValidation.Invalid(SpatialAssistantRoutinesErrorKind.InvalidSchedule)
                if (parsed !in MIN_INTERVAL_MINUTES..MAX_INTERVAL_MINUTES) {
                    return RoutineDraftValidation.Invalid(SpatialAssistantRoutinesErrorKind.InvalidSchedule)
                }
                everyMinutes = parsed
            }
            ScheduledTask.CRON -> {
                val cronAllowed = demoMode ||
                    ScheduledTask.CRON_FEATURE in hubFeatures ||
                    existing?.repeats == ScheduledTask.CRON ||
                    !existing?.cron.isNullOrBlank()
                if (!cronAllowed) {
                    return RoutineDraftValidation.Invalid(SpatialAssistantRoutinesErrorKind.Unsupported)
                }
                val cleanCron = draft.cronText.trim()
                if (!isValidCronExpression(cleanCron)) {
                    return RoutineDraftValidation.Invalid(SpatialAssistantRoutinesErrorKind.InvalidSchedule)
                }
                cron = cleanCron
            }
            ScheduledTask.ONCE -> {
                val cleanAt = draft.onceAtText.trim().ifEmpty { existing?.at.orEmpty().trim() }
                val parsed = runCatching { Instant.parse(cleanAt) }.getOrNull()
                    ?: return RoutineDraftValidation.Invalid(SpatialAssistantRoutinesErrorKind.InvalidSchedule)
                at = parsed.toString()
            }
            else -> return RoutineDraftValidation.Invalid(SpatialAssistantRoutinesErrorKind.InvalidSchedule)
        }

        val existingNoteText = existing?.stateNote?.text.orEmpty()
        val stateNoteChanged = repeats != ScheduledTask.ONCE &&
            draft.stateText != null &&
            draft.stateText != existingNoteText
        val validatedStateText: String? = if (stateNoteChanged) {
            val bytes = draft.stateText.toByteArray(Charsets.UTF_8).size
            if (bytes > ScheduledTask.STATE_NOTE_MAX_BYTES) {
                return RoutineDraftValidation.Invalid(SpatialAssistantRoutinesErrorKind.StateNoteTooLong)
            }
            draft.stateText
        } else {
            null
        }
        val stateRevision: Long? = if (validatedStateText != null) existing?.stateNote?.revision else null

        val freshFlag: Boolean? = if (repeats == ScheduledTask.ONCE) {
            null
        } else if (existing == null) {
            if (draft.freshEachRun) true else null
        } else if (draft.freshEachRun != existing.startsFreshEachRun) {
            draft.freshEachRun
        } else {
            existing.freshEachRun
        }

        val base = existing ?: ScheduledTask()
        val updated = base.copy(
            title = title,
            prompt = prompt,
            tags = normalizedTags,
            tagsPatch = if (existing != null) normalizedTags else normalizedTags.takeIf { it.isNotEmpty() },
            repeats = repeats,
            time = time,
            weekdays = weekdays,
            everyMinutes = everyMinutes,
            cron = cron,
            at = at,
            enabled = draft.enabled,
            freshEachRun = freshFlag,
            stateText = validatedStateText,
            stateRevision = stateRevision,
        )
        return RoutineDraftValidation.Valid(updated)
    }

    fun visibleTasks(
        tasks: List<ScheduledTask>,
        selectedTag: String?,
    ): List<ScheduledTask> = ScheduleTags.filterTasks(tasks, selectedTag).sortedWith(
        compareBy<ScheduledTask>(
            { !it.enabled },
            { it.nextRun?.takeIf(String::isNotBlank) ?: "9999-99-99" },
            { it.title.lowercase() },
            { it.id },
        ),
    )

    fun isTaskSkippable(task: ScheduledTask): Boolean =
        task.canSkipNext && !task.nextRun.isNullOrBlank() && task.skipNextAt.isNullOrBlank()

    fun hasPendingSkip(task: ScheduledTask): Boolean =
        !task.skipNextAt.isNullOrBlank() && !task.skipNextToken.isNullOrBlank()

    fun canPauseWatch(watch: ExternalWatch): Boolean =
        watch.status == ExternalWatchStatus.Active

    fun canResumeWatch(watch: ExternalWatch): Boolean =
        watch.status == ExternalWatchStatus.Paused || watch.status == ExternalWatchStatus.Completed

    fun visibleWatches(
        watches: List<ExternalWatch>,
        filter: SpatialWatchFilter,
    ): List<ExternalWatch> {
        val filtered = when (filter) {
            SpatialWatchFilter.All -> watches
            SpatialWatchFilter.Active -> watches.filter { it.status == ExternalWatchStatus.Active }
            SpatialWatchFilter.Paused -> watches.filter { it.status == ExternalWatchStatus.Paused }
            SpatialWatchFilter.Completed -> watches.filter { it.status == ExternalWatchStatus.Completed }
        }
        return filtered.sortedWith(
            compareBy<ExternalWatch>(
                {
                    when (it.status) {
                        ExternalWatchStatus.Active -> 0
                        ExternalWatchStatus.Paused -> 1
                        ExternalWatchStatus.Completed -> 2
                        is ExternalWatchStatus.Other -> 3
                    }
                },
                { it.title.lowercase() },
                { it.id },
            ),
        )
    }

    fun classifyFailure(error: Throwable): Pair<SpatialAssistantRoutinesErrorKind, String?> = when (error) {
        is ScheduleSkipUnsupportedException -> SpatialAssistantRoutinesErrorKind.SkipUnsupported to null
        is ScheduleSkipConflictException -> SpatialAssistantRoutinesErrorKind.SkipConflict to sanitizeDetail(error.message)
        is ExternalWatchesUnsupportedException -> SpatialAssistantRoutinesErrorKind.WatchesUnsupported to null
        is ExternalWatchesForbiddenException -> SpatialAssistantRoutinesErrorKind.WatchesForbidden to sanitizeDetail(error.message)
        is ExternalWatchAlreadyCompletedException -> SpatialAssistantRoutinesErrorKind.WatchAlreadyCompleted to sanitizeDetail(error.message)
        is ExternalWatchNotFoundException -> SpatialAssistantRoutinesErrorKind.WatchNotFound to sanitizeDetail(error.message)
        is AssistantRefused -> SpatialAssistantRoutinesErrorKind.Refused to sanitizeDetail(error.message)
        is HubFailure -> {
            val kind = when (error.status) {
                403 -> SpatialAssistantRoutinesErrorKind.Forbidden
                404 -> SpatialAssistantRoutinesErrorKind.NotFound
                405, 501 -> SpatialAssistantRoutinesErrorKind.Unsupported
                409 -> SpatialAssistantRoutinesErrorKind.Refused
                else -> SpatialAssistantRoutinesErrorKind.Failed
            }
            kind to sanitizeDetail(error.message)
        }
        is UnsupportedOperationException -> SpatialAssistantRoutinesErrorKind.Unsupported to null
        else -> SpatialAssistantRoutinesErrorKind.Failed to sanitizeDetail(error.message)
    }

    fun sanitizeDetail(raw: String?): String? {
        val trimmed = raw?.trim()?.takeIf(String::isNotEmpty) ?: return null
        val cleaned = REDACT_AUTH_REGEX.replace(trimmed, "[redacted]")
            .replace('\n', ' ')
            .replace('\r', ' ')
            .replace(Regex("\\s+"), " ")
            .trim()
        return cleaned.take(MAX_DETAIL_CHARS).takeIf(String::isNotEmpty)
    }

    internal fun buildDemoCronPreview(expression: String): CronPreview? {
        val clean = expression.trim()
        if (!isValidCronExpression(clean)) return null
        return CronPreview(
            cron = clean,
            text = "Scheduled ($clean)",
            timezone = "UTC",
            nextRuns = listOf(
                "2026-12-21T09:00:00Z",
                "2026-12-22T09:00:00Z",
                "2026-12-23T09:00:00Z",
            ),
        )
    }

    internal fun buildDemoState(
        hubGeneration: Long,
        demoMachineId: String = "demo-mac-studio",
        demoAssistantSessionId: String = "demo-main",
        copy: SpatialAssistantRoutinesDemoCopy = SpatialAssistantRoutinesDemoCopy(),
    ): SpatialAssistantRoutinesState {
        val tasks = listOf(
            ScheduledTask(
                id = "demo-task-morning",
                title = copy.task1Title,
                prompt = copy.task1Prompt,
                tags = listOf(copy.task1TagDaily, copy.task1TagBrief),
                repeats = ScheduledTask.DAILY,
                time = "08:30",
                weekdays = listOf(1, 2, 3, 4, 5),
                enabled = true,
                freshEachRun = false,
                stateNote = TaskStateNote(
                    text = copy.task1StateNote,
                    revision = 2L,
                    updatedAt = "2026-12-20T08:30:12Z",
                ),
                nextRun = "2026-12-21T08:30:00Z",
                lastRun = "2026-12-20T08:30:00Z",
                lastPhase = "succeeded",
                canSkipNext = true,
                startGrant = StartGrant(kinds = listOf("run")),
            ),
            ScheduledTask(
                id = "demo-task-triage",
                title = copy.task2Title,
                prompt = copy.task2Prompt,
                tags = listOf(copy.task2TagDev),
                repeats = ScheduledTask.INTERVAL,
                everyMinutes = 60,
                enabled = true,
                freshEachRun = true,
                nextRun = "2026-12-21T00:00:00Z",
                lastRun = "2026-12-20T23:00:00Z",
                lastPhase = "running",
                canSkipNext = true,
            ),
            ScheduledTask(
                id = "demo-task-weekly",
                title = copy.task3Title,
                prompt = copy.task3Prompt,
                tags = listOf(copy.task1TagBrief, copy.task2TagDev),
                repeats = ScheduledTask.CRON,
                cron = "0 18 * * 0",
                cronText = copy.task3CronText,
                enabled = false,
                lastRun = "2026-12-13T18:00:00Z",
                lastPhase = "failed",
                lastError = copy.run3Error,
            ),
        )
        val runs = listOf(
            Run(
                id = "demo-run-1",
                kind = "task",
                title = copy.task1Title,
                at = "2026-12-20T08:30:00Z",
                phase = "succeeded",
                status = "ok",
                quiet = true,
                summary = copy.run1Summary,
                refId = "demo-task-morning",
                machineId = demoMachineId,
                sessionId = demoAssistantSessionId,
            ),
            Run(
                id = "demo-run-2",
                kind = "task",
                title = copy.task2Title,
                at = "2026-12-20T23:00:00Z",
                phase = "running",
                refId = "demo-task-triage",
                machineId = demoMachineId,
                sessionId = demoAssistantSessionId,
            ),
            Run(
                id = "demo-run-3",
                kind = "task",
                title = copy.task3Title,
                at = "2026-12-13T18:00:00Z",
                phase = "failed",
                status = "failed",
                error = copy.run3Error,
                refId = "demo-task-weekly",
            ),
            Run(
                id = "demo-run-4",
                kind = "task",
                title = copy.task1Title,
                at = "2026-12-19T08:30:00Z",
                phase = "skipped",
                status = "skipped",
                ownerSkipped = true,
                refId = "demo-task-morning",
            ),
        )
        val watches = listOf(
            ExternalWatch(
                id = "demo-watch-ci",
                title = copy.watch1Title,
                source = "github",
                sourceLabel = copy.watch1Source,
                sourceDetail = copy.watch1Detail,
                matchSummary = copy.watch1Match,
                onMatch = ExternalWatchAction.Wake,
                onMatchLabel = copy.watch1ActionLabel,
                oneShot = false,
                lifecycleLabel = copy.watch1Lifecycle,
                status = ExternalWatchStatus.Active,
                statusLabel = copy.watch1Status,
                triggerCount = 4,
                lastTriggeredAt = "2026-12-20T19:15:00Z",
            ),
            ExternalWatch(
                id = "demo-watch-ux",
                title = copy.watch2Title,
                source = "feishu",
                sourceLabel = copy.watch2Source,
                sourceDetail = copy.watch2Detail,
                matchSummary = copy.watch2Match,
                onMatch = ExternalWatchAction.Notify,
                onMatchLabel = copy.watch2ActionLabel,
                oneShot = false,
                lifecycleLabel = copy.watch2Lifecycle,
                status = ExternalWatchStatus.Paused,
                statusLabel = copy.watch2Status,
                triggerCount = 1,
                lastTriggeredAt = "2026-12-18T11:20:00Z",
            ),
            ExternalWatch(
                id = "demo-watch-sdk",
                title = copy.watch3Title,
                source = "rss",
                sourceLabel = copy.watch3Source,
                sourceDetail = copy.watch3Detail,
                matchSummary = copy.watch3Match,
                onMatch = ExternalWatchAction.Notify,
                onMatchLabel = copy.watch3ActionLabel,
                oneShot = true,
                lifecycleLabel = copy.watch3Lifecycle,
                status = ExternalWatchStatus.Completed,
                statusLabel = copy.watch3Status,
                triggerCount = 1,
                lastTriggeredAt = "2026-12-15T10:00:00Z",
            ),
        )
        return SpatialAssistantRoutinesState(
            hubGeneration = hubGeneration,
            loaded = true,
            tasks = tasks,
            runs = runs,
            watches = watches,
            watchCounts = ExternalWatchCounts.of(watches),
        )
    }
}
