package persona.spacepro

import java.io.File
import javax.xml.parsers.DocumentBuilderFactory
import kotlinx.coroutines.CompletableDeferred
import kotlinx.coroutines.ExperimentalCoroutinesApi
import kotlinx.coroutines.flow.MutableStateFlow
import kotlinx.coroutines.test.StandardTestDispatcher
import kotlinx.coroutines.test.TestScope
import kotlinx.coroutines.test.advanceUntilIdle
import kotlinx.coroutines.test.runTest
import kotlinx.serialization.json.JsonPrimitive
import org.junit.Assert.assertEquals
import org.junit.Assert.assertFalse
import org.junit.Assert.assertNotNull
import org.junit.Assert.assertNull
import org.junit.Assert.assertTrue
import org.junit.Test
import org.w3c.dom.Element
import persona.core.contracts.ExternalWatch
import persona.core.contracts.ExternalWatchAction
import persona.core.contracts.ExternalWatchCounts
import persona.core.contracts.ExternalWatchList
import persona.core.contracts.ExternalWatchStatus
import persona.core.contracts.Session
import persona.core.contracts.SessionKey
import persona.core.contracts.api.AssistantConfig
import persona.core.contracts.api.AssistantManagement
import persona.core.contracts.api.AssistantNotes
import persona.core.contracts.api.CronPreview
import persona.core.contracts.api.ExternalWatchAlreadyCompletedException
import persona.core.contracts.api.ExternalWatchNotFoundException
import persona.core.contracts.api.ExternalWatchesForbiddenException
import persona.core.contracts.api.ExternalWatchesUnsupportedException
import persona.core.contracts.api.MemoryFile
import persona.core.contracts.api.Run
import persona.core.contracts.api.ScheduleSkipConflictException
import persona.core.contracts.api.ScheduleSkipUnsupportedException
import persona.core.contracts.api.ScheduledRunPhase
import persona.core.contracts.api.ScheduledTask
import persona.core.contracts.api.ScheduledTaskPatch
import persona.core.contracts.api.StartGrant
import persona.core.contracts.api.TaskStateNote
import persona.core.hub.HubError
import persona.core.hub.HubFailure
import persona.spacepro.state.RoutineDraftValidation
import persona.spacepro.state.SpatialAssistantRoutinesCoordinator
import persona.spacepro.state.SpatialAssistantRoutinesErrorKind
import persona.spacepro.state.SpatialAssistantRoutinesModel
import persona.spacepro.state.SpatialAssistantRoutinesNoticeKind
import persona.spacepro.state.SpatialRoutineDraft
import persona.spacepro.state.SpatialUiState
import persona.spacepro.state.SpatialWatchFilter

@OptIn(ExperimentalCoroutinesApi::class)
class SpaceProWave42AssistantRoutinesTest {

    // ---- Pure Model Unit Tests ----

    @Test
    fun model_validatesSchedulesTagsStateBytesAndFeatureGating() {
        // Daily valid
        val daily = SpatialAssistantRoutinesModel.validateDraft(
            existing = null,
            draft = SpatialRoutineDraft(
                title = "  Morning Brief ",
                prompt = "Summarize blockers",
                repeats = ScheduledTask.DAILY,
                timeText = "08:30",
                weekdays = listOf(5, 1, 1, 9),
                tagsText = "daily, briefing, daily",
                enabled = true,
                freshEachRun = true,
            ),
        )
        assertTrue(daily is RoutineDraftValidation.Valid)
        val dailyTask = (daily as RoutineDraftValidation.Valid).task
        assertEquals("Morning Brief", dailyTask.title)
        assertEquals("08:30", dailyTask.time)
        assertEquals(listOf(1, 5), dailyTask.weekdays)
        assertEquals(listOf("daily", "briefing"), dailyTask.tags)
        assertEquals(true, dailyTask.freshEachRun)

        // Single-digit daily hour accepted & normalized to HH:MM (matching server Hhmm contract)
        val singleDigitHour = SpatialAssistantRoutinesModel.validateDraft(
            null,
            SpatialRoutineDraft(title = "Nine", prompt = "Go", repeats = ScheduledTask.DAILY, timeText = "9:05"),
        )
        assertTrue(singleDigitHour is RoutineDraftValidation.Valid)
        assertEquals("09:05", (singleDigitHour as RoutineDraftValidation.Valid).task.time)

        // Invalid time & server minEvery = 5 interval bounds
        assertEquals(
            RoutineDraftValidation.Invalid(SpatialAssistantRoutinesErrorKind.InvalidSchedule),
            SpatialAssistantRoutinesModel.validateDraft(
                null,
                SpatialRoutineDraft(title = "Bad", prompt = "Go", repeats = ScheduledTask.DAILY, timeText = "25:99"),
            ),
        )
        assertEquals(
            RoutineDraftValidation.Invalid(SpatialAssistantRoutinesErrorKind.InvalidSchedule),
            SpatialAssistantRoutinesModel.validateDraft(
                null,
                SpatialRoutineDraft(title = "Bad", prompt = "Go", repeats = ScheduledTask.INTERVAL, everyMinutesText = "4"),
            ),
        )
        val minValidInterval = SpatialAssistantRoutinesModel.validateDraft(
            null,
            SpatialRoutineDraft(title = "Five", prompt = "Go", repeats = ScheduledTask.INTERVAL, everyMinutesText = "5"),
        )
        assertTrue(minValidInterval is RoutineDraftValidation.Valid)
        assertEquals(5, (minValidInterval as RoutineDraftValidation.Valid).task.everyMinutes)
        assertEquals(
            RoutineDraftValidation.Invalid(SpatialAssistantRoutinesErrorKind.InvalidSchedule),
            SpatialAssistantRoutinesModel.validateDraft(
                null,
                SpatialRoutineDraft(title = "Bad", prompt = "Go", repeats = ScheduledTask.INTERVAL, everyMinutesText = "20000"),
            ),
        )

        // Cron requires hub feature unless demoMode or existing cron task
        assertEquals(
            RoutineDraftValidation.Invalid(SpatialAssistantRoutinesErrorKind.Unsupported),
            SpatialAssistantRoutinesModel.validateDraft(
                existing = null,
                draft = SpatialRoutineDraft(title = "Cron", prompt = "Run", repeats = ScheduledTask.CRON, cronText = "0 9 * * 1-5"),
                hubFeatures = emptySet(),
                demoMode = false,
            ),
        )
        val cronValid = SpatialAssistantRoutinesModel.validateDraft(
            existing = null,
            draft = SpatialRoutineDraft(title = "Cron", prompt = "Run", repeats = ScheduledTask.CRON, cronText = "0 9 * * 1-5"),
            hubFeatures = setOf(ScheduledTask.CRON_FEATURE),
            demoMode = false,
        )
        assertTrue(cronValid is RoutineDraftValidation.Valid)
        assertTrue(SpatialAssistantRoutinesModel.isValidCronExpression("@daily"))
        assertFalse(SpatialAssistantRoutinesModel.isValidCronExpression("bad cron"))

        // State note UTF-8 byte ceiling (multibyte CJK chars count as 3 bytes each)
        val existingTask = ScheduledTask(
            id = "t1",
            title = "Routine",
            prompt = "Go",
            repeats = ScheduledTask.DAILY,
            time = "09:00",
            stateNote = TaskStateNote(text = "old", revision = 4L),
        )
        val oversizedNote = "中".repeat(1400) // 4200 UTF-8 bytes > 4096
        assertEquals(
            RoutineDraftValidation.Invalid(SpatialAssistantRoutinesErrorKind.StateNoteTooLong),
            SpatialAssistantRoutinesModel.validateDraft(
                existing = existingTask,
                draft = SpatialRoutineDraft(
                    title = "Routine",
                    prompt = "Go",
                    repeats = ScheduledTask.DAILY,
                    timeText = "09:00",
                    stateText = oversizedNote,
                ),
            ),
        )
        // Clearing tags on existing task explicitly sends emptyList() in tagsPatch
        val clearedTags = SpatialAssistantRoutinesModel.validateDraft(
            existing = existingTask.copy(tags = listOf("ops")),
            draft = SpatialRoutineDraft(
                title = "Routine",
                prompt = "Go",
                repeats = ScheduledTask.DAILY,
                timeText = "09:00",
                tagsText = "",
                stateText = "updated note",
            ),
        ) as RoutineDraftValidation.Valid
        assertEquals(emptyList<String>(), clearedTags.task.tagsPatch)
        assertEquals("updated note", clearedTags.task.stateText)
        assertEquals(4L, clearedTags.task.stateRevision)

        // P1-1: Converting an existing CRON task to DAILY explicitly emits cron = "" so server clears cron rule.
        val existingCron = ScheduledTask(
            id = "t-cron",
            title = "Weekly",
            prompt = "Digest",
            repeats = ScheduledTask.CRON,
            cron = "0 18 * * 0",
        )
        val converted = SpatialAssistantRoutinesModel.validateDraft(
            existing = existingCron,
            draft = SpatialRoutineDraft(
                title = "Daily",
                prompt = "Digest",
                repeats = ScheduledTask.DAILY,
                timeText = "09:00",
                stateText = "",
            ),
        ) as RoutineDraftValidation.Valid
        assertEquals("", converted.task.cron)
        assertEquals(JsonPrimitive(""), converted.task.editable()["cron"])
        // P1-2: Saving a note-less repeating task with untouched empty stateText omits state_text on the wire.
        assertNull(converted.task.stateText)
        assertNull(converted.task.editable()["state_text"])

        // > 16 tags rejected
        val tooManyTags = (1..17).joinToString(",") { "tag$it" }
        assertEquals(
            RoutineDraftValidation.Invalid(SpatialAssistantRoutinesErrorKind.InvalidTags),
            SpatialAssistantRoutinesModel.validateDraft(
                null,
                SpatialRoutineDraft(title = "Tags", prompt = "Go", repeats = ScheduledTask.DAILY, timeText = "09:00", tagsText = tooManyTags),
            ),
        )
    }

    @Test
    fun model_errorClassificationAndSecretRedaction() {
        assertEquals(
            SpatialAssistantRoutinesErrorKind.SkipUnsupported,
            SpatialAssistantRoutinesModel.classifyFailure(ScheduleSkipUnsupportedException()).first,
        )
        assertEquals(
            SpatialAssistantRoutinesErrorKind.SkipConflict,
            SpatialAssistantRoutinesModel.classifyFailure(ScheduleSkipConflictException("changed")).first,
        )
        assertEquals(
            SpatialAssistantRoutinesErrorKind.WatchesUnsupported,
            SpatialAssistantRoutinesModel.classifyFailure(ExternalWatchesUnsupportedException()).first,
        )
        assertEquals(
            SpatialAssistantRoutinesErrorKind.WatchesForbidden,
            SpatialAssistantRoutinesModel.classifyFailure(ExternalWatchesForbiddenException()).first,
        )
        assertEquals(
            SpatialAssistantRoutinesErrorKind.WatchAlreadyCompleted,
            SpatialAssistantRoutinesModel.classifyFailure(ExternalWatchAlreadyCompletedException()).first,
        )
        assertEquals(
            SpatialAssistantRoutinesErrorKind.WatchNotFound,
            SpatialAssistantRoutinesModel.classifyFailure(ExternalWatchNotFoundException()).first,
        )
        val (kind, detail) = SpatialAssistantRoutinesModel.classifyFailure(
            HubFailure(HubError.Server, "Rejected Bearer secret-xyz-999 token=abcd", status = 403, retryable = false),
        )
        assertEquals(SpatialAssistantRoutinesErrorKind.Forbidden, kind)
        assertNotNull(detail)
        assertFalse(detail!!.contains("secret-xyz-999"))
        assertFalse(detail.contains("abcd"))
        assertTrue(detail.contains("[redacted]"))
    }

    // ---- Live Coordinator Tests ----

    private class FakeRoutinesManagement : AssistantManagement {
        val routedCalls = mutableListOf<Pair<String?, String>>()
        var tasksList = mutableListOf(
            ScheduledTask(
                id = "t-daily",
                title = "Morning Brief",
                prompt = "Summarize day",
                tags = listOf("daily"),
                repeats = ScheduledTask.DAILY,
                time = "08:30",
                enabled = true,
                nextRun = "2026-12-21T08:30:00Z",
                canSkipNext = true,
                startGrant = StartGrant(kinds = listOf("run")),
            ),
        )
        var runsList = mutableListOf(
            Run(
                id = "r1",
                kind = "task",
                title = "Morning Brief",
                at = "2026-12-20T08:30:00Z",
                phase = "succeeded",
                status = "ok",
                machineId = "m1",
                sessionId = "s1",
            ),
        )
        var watchesList = mutableListOf(
            ExternalWatch(
                id = "w-active",
                title = "CI Alerts",
                source = "github",
                sourceLabel = "GitHub",
                onMatch = ExternalWatchAction.Wake,
                status = ExternalWatchStatus.Active,
            ),
            ExternalWatch(
                id = "w-paused",
                title = "Design Review",
                source = "feishu",
                sourceLabel = "Feishu",
                onMatch = ExternalWatchAction.Notify,
                status = ExternalWatchStatus.Paused,
            ),
            ExternalWatch(
                id = "w-done",
                title = "One-shot Release",
                source = "rss",
                sourceLabel = "Web",
                onMatch = ExternalWatchAction.Notify,
                oneShot = true,
                status = ExternalWatchStatus.Completed,
            ),
        )
        var patchUnsupported = false
        var watchesUnsupported = false
        var watchesForbidden = false
        var nextError: Throwable? = null
        var failNextTasksRead: Throwable? = null
        var mutationGate: CompletableDeferred<Unit>? = null

        override fun forManager(manager: String?): AssistantManagement = Scoped(manager)

        private inner class Scoped(private val manager: String?) : AssistantManagement {
            override fun forManager(manager: String?): AssistantManagement = Scoped(manager)
            override suspend fun warm() = Unit
            override suspend fun config(): AssistantConfig = AssistantConfig()
            override suspend fun endConversation(session: SessionKey) = Unit
            override suspend fun notes(): AssistantNotes = AssistantNotes()
            override suspend fun setNotes(text: String) = Unit
            override suspend fun memory(): List<MemoryFile> = emptyList()
            override suspend fun saveMemory(name: String, content: String) = Unit
            override suspend fun deleteMemory(name: String) = Unit

            override suspend fun tasks(): List<ScheduledTask> {
                routedCalls += manager to "tasks"
                failNextTasksRead?.let { failNextTasksRead = null; throw it }
                return tasksList.toList()
            }

            override suspend fun saveTask(task: ScheduledTask): ScheduledTask {
                routedCalls += manager to "saveTask:${task.id.ifBlank { "new" }}"
                mutationGate?.await()
                nextError?.let { nextError = null; throw it }
                val saved = task.copy(id = task.id.ifBlank { "t-created" }, tagsPatch = null)
                val idx = tasksList.indexOfFirst { it.id == saved.id }
                if (idx >= 0) tasksList[idx] = saved else tasksList.add(0, saved)
                return saved
            }

            override suspend fun patchTask(id: String, patch: ScheduledTaskPatch): ScheduledTask {
                routedCalls += manager to "patchTask:$id"
                if (patchUnsupported) throw HubFailure(HubError.Server, "Method Not Allowed", status = 405, retryable = false)
                nextError?.let { nextError = null; throw it }
                val idx = tasksList.indexOfFirst { it.id == id }
                val updated = tasksList[idx].copy(enabled = patch.enabled ?: tasksList[idx].enabled)
                tasksList[idx] = updated
                return updated
            }

            override suspend fun deleteTask(id: String) {
                routedCalls += manager to "deleteTask:$id"
                nextError?.let { nextError = null; throw it }
                tasksList.removeAll { it.id == id }
            }

            override suspend fun runTask(id: String): SessionKey {
                routedCalls += manager to "runTask:$id"
                nextError?.let { nextError = null; throw it }
                runsList.add(0, Run(id = "r-manual", kind = "task", title = "Manual", phase = "running", manual = true, machineId = "m1", sessionId = "s-run"))
                return SessionKey("m1", "s-run")
            }

            override suspend fun freshTask(id: String): ScheduledTask {
                routedCalls += manager to "freshTask:$id"
                nextError?.let { nextError = null; throw it }
                val idx = tasksList.indexOfFirst { it.id == id }
                val updated = tasksList[idx].copy(runSessionId = null)
                tasksList[idx] = updated
                return updated
            }

            override suspend fun previewCron(expression: String): CronPreview {
                routedCalls += manager to "previewCron:$expression"
                return CronPreview(cron = expression, text = "Weekdays at 09:00", timezone = "UTC", nextRuns = listOf("2026-12-21T09:00:00Z"))
            }

            override suspend fun skipNextTask(id: String, at: String): ScheduledTask {
                routedCalls += manager to "skipNext:$id:$at"
                nextError?.let { nextError = null; throw it }
                val idx = tasksList.indexOfFirst { it.id == id }
                val updated = tasksList[idx].copy(skipNextAt = at, skipNextToken = "tok-1")
                tasksList[idx] = updated
                return updated
            }

            override suspend fun clearSkipNextTask(id: String, at: String, token: String): ScheduledTask {
                routedCalls += manager to "clearSkip:$id:$token"
                nextError?.let { nextError = null; throw it }
                val idx = tasksList.indexOfFirst { it.id == id }
                val updated = tasksList[idx].copy(skipNextAt = null, skipNextToken = null)
                tasksList[idx] = updated
                return updated
            }

            override suspend fun revokeTaskStartGrant(id: String, kind: String?): ScheduledTask {
                routedCalls += manager to "revokeGrant:$id"
                nextError?.let { nextError = null; throw it }
                val idx = tasksList.indexOfFirst { it.id == id }
                val updated = tasksList[idx].copy(startGrant = null)
                tasksList[idx] = updated
                return updated
            }

            override suspend fun runs(): List<Run> {
                routedCalls += manager to "runs"
                return runsList.toList()
            }

            override suspend fun watches(): ExternalWatchList {
                routedCalls += manager to "watches"
                if (watchesUnsupported) throw ExternalWatchesUnsupportedException()
                if (watchesForbidden) throw ExternalWatchesForbiddenException()
                return ExternalWatchList(watches = watchesList.toList(), counts = ExternalWatchCounts.of(watchesList))
            }

            override suspend fun pauseWatch(id: String): ExternalWatch {
                routedCalls += manager to "pauseWatch:$id"
                nextError?.let { nextError = null; throw it }
                val idx = watchesList.indexOfFirst { it.id == id }
                val updated = watchesList[idx].copy(status = ExternalWatchStatus.Paused)
                watchesList[idx] = updated
                return updated
            }

            override suspend fun resumeWatch(id: String): ExternalWatch {
                routedCalls += manager to "resumeWatch:$id"
                nextError?.let { nextError = null; throw it }
                val idx = watchesList.indexOfFirst { it.id == id }
                val updated = watchesList[idx].copy(status = ExternalWatchStatus.Active)
                watchesList[idx] = updated
                return updated
            }

            override suspend fun deleteWatch(id: String) {
                routedCalls += manager to "deleteWatch:$id"
                nextError?.let { nextError = null; throw it }
                watchesList.removeAll { it.id == id }
            }
        }

        private val defaultScoped = Scoped(null)
        override suspend fun warm() = defaultScoped.warm()
        override suspend fun config(): AssistantConfig = defaultScoped.config()
        override suspend fun endConversation(session: SessionKey) = defaultScoped.endConversation(session)
        override suspend fun tasks(): List<ScheduledTask> = defaultScoped.tasks()
        override suspend fun saveTask(task: ScheduledTask): ScheduledTask = defaultScoped.saveTask(task)
        override suspend fun deleteTask(id: String) = defaultScoped.deleteTask(id)
        override suspend fun runTask(id: String): SessionKey = defaultScoped.runTask(id)
        override suspend fun freshTask(id: String): ScheduledTask = defaultScoped.freshTask(id)
        override suspend fun runs(): List<Run> = defaultScoped.runs()
        override suspend fun notes(): AssistantNotes = defaultScoped.notes()
        override suspend fun setNotes(text: String) = defaultScoped.setNotes(text)
        override suspend fun memory(): List<MemoryFile> = defaultScoped.memory()
        override suspend fun saveMemory(name: String, content: String) = defaultScoped.saveMemory(name, content)
        override suspend fun deleteMemory(name: String) = defaultScoped.deleteMemory(name)
    }

    @Test
    fun liveCoordinator_enforcesManagerScopingMutationsFallbackSkipConflictAndWatchLifecycle() = runTest {
        val dispatcher = StandardTestDispatcher(testScheduler)
        val scope = TestScope(dispatcher)
        val lock = Any()
        val opsSession = Session(
            machineId = "m1",
            sessionId = "s-ops",
            title = "Ops Assistant",
            assistant = true,
            manager = "ops",
            status = "idle",
            state = "idle",
        )
        val state = MutableStateFlow(
            SpatialUiState(
                hubFeatures = setOf(ScheduledTask.CRON_FEATURE),
                sessions = listOf(opsSession),
                selectedAssistantSessionKey = opsSession.key,
            ),
        )
        val openedSessions = mutableListOf<SessionKey>()
        val fakeApi = FakeRoutinesManagement()
        val coordinator = SpatialAssistantRoutinesCoordinator(
            hubStorageLock = lock,
            state = state,
            defaultScope = scope,
            currentGenLocked = { 2L },
            activeScopeLocked = { scope },
            activeLiveConnectionLocked = { null },
            activeTokenLocked = { null },
            activeHubUrlLocked = { null },
            activeDemoHubLocked = { null },
            onOpenRunSession = { key, _ -> openedSessions += key },
            ioDispatcher = dispatcher,
        ).apply { assistantManagementOverride = fakeApi }

        coordinator.refresh(expectedHubGen = 2L)
        advanceUntilIdle()
        assertTrue(state.value.assistantRoutines.loaded)
        assertEquals("ops", state.value.assistantRoutines.loadedManager)
        assertEquals(1, state.value.assistantRoutines.tasks.size)
        assertEquals(1, state.value.assistantRoutines.runs.size)
        assertEquals(3, state.value.assistantRoutines.watches.size)
        assertTrue(fakeApi.routedCalls.all { it.first == "ops" })

        // Cron preview runs independently
        coordinator.previewCron("0 9 * * 1-5", expectedHubGen = 2L)
        advanceUntilIdle()
        assertEquals("Weekdays at 09:00", state.value.assistantRoutines.cronPreview.preview?.text)

        // Create vs Edit emit distinct notices
        coordinator.saveRoutine(
            existingTaskId = null,
            draft = SpatialRoutineDraft(title = "Interval Check", prompt = "Ping", repeats = ScheduledTask.INTERVAL, everyMinutesText = "30"),
            expectedHubGen = 2L,
        )
        advanceUntilIdle()
        assertEquals(SpatialAssistantRoutinesNoticeKind.TaskCreated, state.value.assistantRoutines.feedbackKind)
        assertEquals(2, state.value.assistantRoutines.tasks.size)

        // Toggle with 405 PATCH falls back seamlessly to PUT saveTask
        fakeApi.patchUnsupported = true
        coordinator.toggleTaskEnabled("t-daily", enabled = false, expectedHubGen = 2L)
        advanceUntilIdle()
        assertEquals(SpatialAssistantRoutinesNoticeKind.TaskToggled, state.value.assistantRoutines.feedbackKind)
        assertFalse(state.value.assistantRoutines.tasks.first { it.id == "t-daily" }.enabled)
        assertTrue(fakeApi.routedCalls.any { it.second == "saveTask:t-daily" })

        // Run Now opens returned session and refreshes run history
        coordinator.runTaskNow("t-daily", expectedHubGen = 2L)
        advanceUntilIdle()
        assertEquals(SpatialAssistantRoutinesNoticeKind.TaskRunStarted, state.value.assistantRoutines.feedbackKind)
        assertEquals(listOf(SessionKey("m1", "s-run")), openedSessions)
        assertEquals(ScheduledRunPhase.Running, state.value.assistantRoutines.runs.first().resolvedPhase)

        // Skip next + Clear skip + Fresh next + Revoke start grant
        coordinator.skipNextRun("t-daily", "2026-12-21T08:30:00Z", expectedHubGen = 2L)
        advanceUntilIdle()
        assertEquals("tok-1", state.value.assistantRoutines.tasks.first { it.id == "t-daily" }.skipNextToken)
        coordinator.clearSkipNextRun("t-daily", "2026-12-21T08:30:00Z", "tok-1", expectedHubGen = 2L)
        advanceUntilIdle()
        assertNull(state.value.assistantRoutines.tasks.first { it.id == "t-daily" }.skipNextToken)

        // Skip conflict preserves SkipConflict banner even if recovery refresh fails
        fakeApi.nextError = ScheduleSkipConflictException("Schedule changed")
        fakeApi.failNextTasksRead = HubFailure(HubError.Server, "Down", status = 502, retryable = true)
        coordinator.skipNextRun("t-daily", "2026-12-21T08:30:00Z", expectedHubGen = 2L)
        advanceUntilIdle()
        assertEquals(SpatialAssistantRoutinesErrorKind.SkipConflict, state.value.assistantRoutines.feedbackErrorKind)

        coordinator.armFreshNextRun("t-daily", expectedHubGen = 2L)
        advanceUntilIdle()
        assertEquals(SpatialAssistantRoutinesNoticeKind.TaskFreshArmed, state.value.assistantRoutines.feedbackKind)

        coordinator.revokeTaskStartGrant("t-daily", null, expectedHubGen = 2L)
        advanceUntilIdle()
        assertNull(state.value.assistantRoutines.tasks.first { it.id == "t-daily" }.startGrant)

        // Watches: pause active, resume paused, reject pausing completed, delete watch
        coordinator.pauseWatch("w-active", expectedHubGen = 2L)
        advanceUntilIdle()
        assertEquals(ExternalWatchStatus.Paused, state.value.assistantRoutines.watches.first { it.id == "w-active" }.status)
        assertEquals(0, state.value.assistantRoutines.watchCounts.active)

        coordinator.resumeWatch("w-paused", expectedHubGen = 2L)
        advanceUntilIdle()
        assertEquals(ExternalWatchStatus.Active, state.value.assistantRoutines.watches.first { it.id == "w-paused" }.status)

        coordinator.pauseWatch("w-done", expectedHubGen = 2L)
        advanceUntilIdle()
        assertEquals(SpatialAssistantRoutinesErrorKind.WatchAlreadyCompleted, state.value.assistantRoutines.feedbackErrorKind)

        // P2-2: Completed one-shot watch can be re-armed/resumed to Active.
        assertTrue(SpatialAssistantRoutinesModel.canResumeWatch(state.value.assistantRoutines.watches.first { it.id == "w-done" }))
        coordinator.resumeWatch("w-done", expectedHubGen = 2L)
        advanceUntilIdle()
        assertEquals(ExternalWatchStatus.Active, state.value.assistantRoutines.watches.first { it.id == "w-done" }.status)
        assertEquals(SpatialAssistantRoutinesNoticeKind.WatchResumed, state.value.assistantRoutines.feedbackKind)

        coordinator.deleteWatch("w-done", expectedHubGen = 2L)
        advanceUntilIdle()
        assertTrue(state.value.assistantRoutines.watches.none { it.id == "w-done" })

        // Deferred refresh during active mutation executes cleanly upon completion
        val gate = CompletableDeferred<Unit>()
        fakeApi.mutationGate = gate
        coordinator.saveRoutine(
            existingTaskId = "t-daily",
            draft = SpatialRoutineDraft(title = "Morning Brief v2", prompt = "Go", repeats = ScheduledTask.DAILY, timeText = "08:45"),
            expectedHubGen = 2L,
        )
        assertTrue(state.value.assistantRoutines.busy)
        val callsBeforeDeferred = fakeApi.routedCalls.size
        coordinator.refresh(expectedHubGen = 2L)
        assertEquals(callsBeforeDeferred, fakeApi.routedCalls.size)
        gate.complete(Unit)
        advanceUntilIdle()
        assertFalse(state.value.assistantRoutines.busy)
        assertTrue(fakeApi.routedCalls.drop(callsBeforeDeferred).any { it.second == "watches" })

        // Manager switch + failed tasks read clears stale previous-manager tasks instead of leaking them!
        val financeSession = opsSession.copy(sessionId = "s-fin", manager = "finance")
        state.value = state.value.copy(sessions = listOf(financeSession), selectedAssistantSessionKey = financeSession.key)
        fakeApi.failNextTasksRead = HubFailure(HubError.Server, "Backend error", status = 502, retryable = true)
        coordinator.refresh(expectedHubGen = 2L)
        advanceUntilIdle()
        assertEquals("finance", state.value.assistantRoutines.loadedManager)
        assertTrue(state.value.assistantRoutines.tasks.isEmpty())

        // Watches 403 -> watchesForbidden = true; Watches 404 -> watchesSupported = false
        fakeApi.watchesForbidden = true
        coordinator.refresh(expectedHubGen = 2L)
        advanceUntilIdle()
        assertTrue(state.value.assistantRoutines.watchesForbidden)

        fakeApi.watchesForbidden = false
        fakeApi.watchesUnsupported = true
        coordinator.refresh(expectedHubGen = 2L)
        advanceUntilIdle()
        assertFalse(state.value.assistantRoutines.watchesSupported)
    }

    @Test
    fun demoMode_supportsFullRoutinesCronAndWatchesLifecycle() = runTest {
        val dispatcher = StandardTestDispatcher(testScheduler)
        val scope = TestScope(dispatcher)
        val lock = Any()
        val demoState = SpatialAssistantRoutinesModel.buildDemoState(hubGeneration = 4L)
        val state = MutableStateFlow(SpatialUiState(assistantRoutines = demoState))
        val coordinator = SpatialAssistantRoutinesCoordinator(
            hubStorageLock = lock,
            state = state,
            defaultScope = scope,
            currentGenLocked = { 4L },
            activeScopeLocked = { scope },
            activeLiveConnectionLocked = { null },
            activeTokenLocked = { null },
            activeHubUrlLocked = { null },
            activeDemoHubLocked = { null },
            isDemoModeLocked = { true },
            ioDispatcher = dispatcher,
        )

        coordinator.previewCron("0 9 * * 1-5", expectedHubGen = 4L)
        assertNotNull(state.value.assistantRoutines.cronPreview.preview)

        coordinator.saveRoutine(
            existingTaskId = null,
            draft = SpatialRoutineDraft(title = "Evening Wrap", prompt = "Wrap up", repeats = ScheduledTask.DAILY, timeText = "20:00"),
            expectedHubGen = 4L,
        )
        advanceUntilIdle()
        assertEquals(4, state.value.assistantRoutines.tasks.size)

        coordinator.skipNextRun("demo-task-morning", "2026-12-21T08:30:00Z", expectedHubGen = 4L)
        advanceUntilIdle()
        assertNotNull(state.value.assistantRoutines.tasks.first { it.id == "demo-task-morning" }.skipNextToken)

        coordinator.pauseWatch("demo-watch-ci", expectedHubGen = 4L)
        advanceUntilIdle()
        assertEquals(ExternalWatchStatus.Paused, state.value.assistantRoutines.watches.first { it.id == "demo-watch-ci" }.status)
        assertEquals(0, state.value.assistantRoutines.watchCounts.active)

        coordinator.resumeWatch("demo-watch-ci", expectedHubGen = 4L)
        advanceUntilIdle()
        assertEquals(ExternalWatchStatus.Active, state.value.assistantRoutines.watches.first { it.id == "demo-watch-ci" }.status)
        assertEquals(1, state.value.assistantRoutines.watchCounts.active)
    }

    @Test
    fun localeStrings_wave42KeysMatchAcrossEnZhJaWithoutRawHubJargon() {
        val resDir = locateResDir()
        val locales = listOf("values", "values-zh", "values-ja")
        val maps = locales.associateWith { folder ->
            parseStringsXml(File(resDir, "$folder/strings.xml"))
                .filterKeys { it.startsWith("spacepro_routines_") }
        }
        val enKeys = maps.getValue("values").keys
        assertTrue("Expected Wave 42 string keys in values/strings.xml", enKeys.size >= 115)
        val placeholderRegex = Regex("""%\d+\$(?:\.\d+)?[sdf]""")
        for (locale in locales) {
            val map = maps.getValue(locale)
            assertEquals("Key mismatch in $locale", enKeys, map.keys)
            for ((k, v) in map) {
                assertTrue("Blank string $k in $locale", v.isNotBlank())
                assertFalse("Banned raw 'Hub' jargon in $locale/$k: $v", Regex("""\bHub\b""").containsMatchIn(v))
                assertFalse("Banned raw 'ハブ' jargon in $locale/$k: $v", v.contains("ハブ"))
            }
            for (k in enKeys) {
                val enPh = placeholderRegex.findAll(maps.getValue("values").getValue(k)).map { it.value }.toList()
                val locPh = placeholderRegex.findAll(map.getValue(k)).map { it.value }.toList()
                assertEquals("Placeholder mismatch for $k in $locale", enPh, locPh)
            }
        }
    }

    private fun locateResDir(): File {
        val candidates = listOf(
            File("src/main/res"),
            File("spacepro/src/main/res"),
            File("android/spacepro/src/main/res"),
        )
        return candidates.first { it.isDirectory }
    }

    private fun parseStringsXml(file: File): Map<String, String> {
        val doc = DocumentBuilderFactory.newInstance().newDocumentBuilder().parse(file)
        val nodes = doc.getElementsByTagName("string")
        val out = LinkedHashMap<String, String>(nodes.length)
        for (i in 0 until nodes.length) {
            val el = nodes.item(i) as Element
            out[el.getAttribute("name")] = el.textContent
        }
        return out
    }
}
