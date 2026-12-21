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
import org.junit.Assert.assertEquals
import org.junit.Assert.assertFalse
import org.junit.Assert.assertNotNull
import org.junit.Assert.assertNull
import org.junit.Assert.assertTrue
import org.junit.Test
import org.w3c.dom.Element
import persona.core.contracts.Item
import persona.core.contracts.Session
import persona.core.contracts.SessionCapabilities
import persona.core.contracts.SessionCompaction
import persona.core.contracts.SessionKey
import persona.core.contracts.api.AssistantConfig
import persona.core.contracts.api.AssistantManagement
import persona.core.contracts.api.AssistantNotes
import persona.core.contracts.api.AssistantRefused
import persona.core.contracts.api.CONVERSATION_GROUPS_MAX
import persona.core.contracts.api.ChatAction
import persona.core.contracts.api.ChatActionResult
import persona.core.contracts.api.ChatActions
import persona.core.contracts.api.ConversationGroup
import persona.core.contracts.api.ConversationGroupAnswer
import persona.core.contracts.api.ConversationGroupColors
import persona.core.contracts.api.ConversationGroupConflictException
import persona.core.contracts.api.ConversationGroupNotFoundException
import persona.core.contracts.api.ConversationGroupUnconfirmedException
import persona.core.contracts.api.ConversationGroupsSetting
import persona.core.contracts.api.ConversationPin
import persona.core.contracts.api.ConversationPinReceipt
import persona.core.contracts.api.ConversationTagFilters
import persona.core.contracts.api.MemoryFile
import persona.core.contracts.api.NewMainResult
import persona.core.contracts.api.Run
import persona.core.contracts.api.ScheduledTask
import persona.core.hub.HubError
import persona.core.hub.HubFailure
import persona.spacepro.state.SpatialAssistantThreadsCoordinator
import persona.spacepro.state.SpatialAssistantThreadsErrorKind
import persona.spacepro.state.SpatialAssistantThreadsModel
import persona.spacepro.state.SpatialAssistantThreadsNoticeKind
import persona.spacepro.state.SpatialAssistantThreadsState
import persona.spacepro.state.SpatialPendingEditedSend
import persona.spacepro.state.SpatialTranscriptActionsModel
import persona.spacepro.state.SpatialTranscriptExportMeta
import persona.spacepro.state.SpatialTranscriptMutationState
import persona.spacepro.state.SpatialTranscriptMutationsCoordinator
import persona.spacepro.state.SpatialUiState
import persona.spacepro.ui.resolveConversationGroupColor

@OptIn(ExperimentalCoroutinesApi::class)
class SpaceProWave40AssistantThreadsTest {

    private fun assistantSession(
        id: String,
        machineId: String = "m1",
        title: String = "Chat $id",
        updatedAt: String = "2026-12-20T10:00:00Z",
        archived: Boolean = false,
        deleted: Boolean = false,
        space: String? = null,
        manager: String? = null,
        tags: List<String>? = null,
        status: String = "idle",
        starting: Boolean = false,
        compaction: SessionCompaction? = null,
    ) = Session(
        machineId = machineId,
        sessionId = id,
        title = title,
        status = status,
        state = status,
        assistant = true,
        archived = archived,
        deleted = deleted,
        space = space,
        manager = manager,
        tags = tags,
        updatedAt = updatedAt,
        starting = starting,
        compaction = compaction,
    )

    // ---- Wave 39 Opus Round 3 P3 Closure Regressions ----

    @Test
    fun wave39P3_surrogateEntitiesAndSelfClosingContextTagsAreHandledSafely() {
        val withSurrogates = "<persona-context kind=\"compaction-recovery\" title=\"&#xD800;&#55296;&#xDFFF;\">internal</persona-context>Keep me"
        assertEquals("Keep me", SpatialTranscriptActionsModel.stripCompactionRecoveryContexts(withSurrogates))

        val legacyJarvis = "<jarvis-context kind=\"compaction-recovery\">old</jarvis-context>After"
        assertEquals("After", SpatialTranscriptActionsModel.stripCompactionRecoveryContexts(legacyJarvis))

        // Self-closing tag must NOT swallow user text up to a later closing tag.
        val selfClosing = "<persona-context kind=\"compaction-recovery\" />Important user text</persona-context>"
        assertEquals(selfClosing, SpatialTranscriptActionsModel.stripCompactionRecoveryContexts(selfClosing))

        // Export never crashes on crafted surrogate numeric HTML entities.
        val exported = SpatialTranscriptActionsModel.exportItemsMarkdown(
            items = listOf(
                Item(
                    id = "u1#0",
                    seq = 1,
                    role = "user",
                    kind = "text",
                    ts = "2026-12-20T10:00:00Z",
                    text = withSurrogates,
                ),
            ),
            meta = SpatialTranscriptExportMeta(title = "Export Safety", agent = "Persona"),
        )
        assertTrue(exported.contains("Keep me"))
    }

    @Test
    fun wave39P3_retryPendingEditedSendRefreshesOnFailureAndDismissCancelsInFlightRetry() = runTest {
        val dispatcher = StandardTestDispatcher(testScheduler)
        val scope = TestScope(dispatcher)
        val lock = Any()
        val sessionKey = SessionKey("m1", "s1")
        val session = assistantSession("s1").copy(
            capabilities = SessionCapabilities(read = true, send = true, rewind = true, editInPlace = true),
        )
        val pending = SpatialPendingEditedSend(
            targetItemId = "u1#0",
            text = "Edited prompt",
            clientMessageId = "cid-42",
            editGroupId = "bg-1",
        )
        val state = MutableStateFlow(
            SpatialUiState(
                sessions = listOf(session),
                transcriptMutationsBySession = mapOf(
                    sessionKey to SpatialTranscriptMutationState(pendingEditedSend = pending),
                ),
            ),
        )
        var refreshCount = 0
        val gate = CompletableDeferred<Unit>()
        val failOnRetry = object : ChatActions {
            override suspend fun isMuted(session: Session): Boolean = false
            override suspend fun execute(session: Session, action: ChatAction): ChatActionResult =
                throw UnsupportedOperationException()
            override suspend fun verify(session: Session, action: ChatAction): ChatActionResult =
                throw UnsupportedOperationException()
            override suspend fun sendEditedMessage(
                session: Session,
                text: String,
                clientMessageId: String,
                editGroupId: String?,
                reuseImagesFromItemId: String?,
                clearDraft: String?,
            ) {
                gate.await()
                throw IllegalStateException("network timeout")
            }
        }
        val coordinator = SpatialTranscriptMutationsCoordinator(
            hubStorageLock = lock,
            state = state,
            defaultScope = scope,
            currentGenLocked = { 1L },
            activeScopeLocked = { scope },
            activeLiveConnectionLocked = { null },
            activeDemoHubLocked = { null },
            onRefreshSessionsAndItems = { _, _ -> refreshCount++ },
            onOpenForkedSession = { _, _ -> },
        ).apply { chatActionsOverride = failOnRetry }

        // 1. Failing retry triggers session+items refresh.
        gate.complete(Unit)
        coordinator.retryPendingEditedSend(sessionKey, expectedHubGen = 1L)
        advanceUntilIdle()
        assertEquals(1, refreshCount)
        assertNotNull(state.value.transcriptMutationsBySession[sessionKey]?.pendingEditedSend)

        // 2. Dismissing while a retry is in flight cancels the retry, clears busy, and prevents resurrection.
        val blockGate = CompletableDeferred<Unit>()
        coordinator.chatActionsOverride = object : ChatActions by failOnRetry {
            override suspend fun sendEditedMessage(
                session: Session,
                text: String,
                clientMessageId: String,
                editGroupId: String?,
                reuseImagesFromItemId: String?,
                clearDraft: String?,
            ) {
                blockGate.await()
                throw IllegalStateException("late failure")
            }
        }
        coordinator.retryPendingEditedSend(sessionKey, expectedHubGen = 1L)
        assertTrue(state.value.transcriptMutationsBySession[sessionKey]?.busy == true)
        coordinator.dismissPendingEditedSend(sessionKey, expectedHubGen = 1L)
        assertNull(state.value.transcriptMutationsBySession[sessionKey])
        blockGate.complete(Unit)
        advanceUntilIdle()
        assertNull(state.value.transcriptMutationsBySession[sessionKey])
    }

    // ---- Wave 40 Pure Model Tests ----

    @Test
    fun model_applyConfigProjectsGroupsPinsAndActiveThreadOrdering() {
        val config = AssistantConfig(
            main = "main-1",
            backgroundSupervisor = "sup-1",
            leaders = listOf("lead-1"),
            conversationPinsSupported = true,
            conversationPinsOrthogonal = false,
            conversationPins = listOf(
                ConversationPin(conversationId = "pin-newest", machineId = "m1"),
                ConversationPin(conversationId = "pin-older", machineId = "m1"),
            ),
            conversationGroups = ConversationGroupsSetting(
                entries = listOf(
                    ConversationGroup(tag = "Work", color = "blue"),
                    ConversationGroup(tag = "Reading", color = "teal"),
                ),
                supported = true,
            ),
            conversationGroupsConditional = true,
        )
        val threadsState = SpatialAssistantThreadsModel.applyConfig(
            prev = SpatialAssistantThreadsState(),
            config = config,
            manager = null,
            hubGen = 7L,
        )
        assertTrue(threadsState.loaded)
        assertEquals(7L, threadsState.hubGeneration)
        assertEquals("main-1", threadsState.mainSessionId)
        assertEquals("sup-1", threadsState.backgroundSupervisorId)
        assertTrue(threadsState.pinsSupported)
        assertFalse(threadsState.pinsOrthogonal)
        assertEquals(listOf("pin-newest", "pin-older"), threadsState.pinnedIds)
        assertTrue(threadsState.groupsSupported)
        assertTrue(threadsState.groupsEditable)
        assertTrue(threadsState.groupsCustomized)

        val sessions = listOf(
            assistantSession("ord-old", updatedAt = "2026-12-20T08:00:00Z", tags = listOf("Reading")),
            assistantSession("lead-1", updatedAt = "2026-12-20T07:00:00Z"),
            assistantSession("pin-older", updatedAt = "2026-12-20T06:00:00Z", tags = listOf("Work", "Reading")),
            assistantSession("ord-new", updatedAt = "2026-12-20T12:00:00Z"),
            assistantSession("main-1", updatedAt = "2026-12-20T05:00:00Z"),
            assistantSession("pin-newest", updatedAt = "2026-12-20T04:00:00Z", tags = listOf("Work")),
            assistantSession("arch-1", archived = true),
            assistantSession("del-1", deleted = true),
            assistantSession("health-1", space = "health"),
        )
        val ordered = SpatialAssistantThreadsModel.activeThreads(
            sessions = sessions,
            threadsState = threadsState,
            fallbackMainId = null,
            activeManager = null,
        )
        assertEquals(
            listOf("main-1", "pin-newest", "pin-older", "lead-1", "ord-new", "ord-old"),
            ordered.map { it.sessionId },
        )

        // First matching group in list order wins (Work before Reading).
        val pinOlder = ordered.first { it.sessionId == "pin-older" }
        assertEquals("Work", SpatialAssistantThreadsModel.groupForSession(pinOlder, threadsState.groups)?.tag)
        val counts = SpatialAssistantThreadsModel.threadCountsByGroup(ordered, threadsState.groups)
        assertEquals(mapOf("Work" to 2, "Reading" to 1), counts)

        // Protection invariants: main and supervisor cannot be archived, deleted, or pinned.
        val mainRow = ordered.first { it.sessionId == "main-1" }
        val supRow = assistantSession("sup-1")
        val leadRow = ordered.first { it.sessionId == "lead-1" }
        val ordRow = ordered.first { it.sessionId == "ord-new" }
        assertFalse(SpatialAssistantThreadsModel.canArchiveThread(mainRow, threadsState, null))
        assertFalse(SpatialAssistantThreadsModel.canDeleteThread(mainRow, threadsState, null))
        assertFalse(SpatialAssistantThreadsModel.canPinThread(mainRow, threadsState, null))
        assertFalse(SpatialAssistantThreadsModel.canArchiveThread(supRow, threadsState, null))
        assertFalse(SpatialAssistantThreadsModel.canDeleteThread(supRow, threadsState, null))
        assertFalse(SpatialAssistantThreadsModel.canPinThread(supRow, threadsState, null))
        // Non-orthogonal pins refuse leaders; orthogonal pins allow them.
        assertFalse(SpatialAssistantThreadsModel.canPinThread(leadRow, threadsState, null))
        assertTrue(SpatialAssistantThreadsModel.canPinThread(leadRow, threadsState.copy(pinsOrthogonal = true), null))
        assertTrue(SpatialAssistantThreadsModel.canPinThread(ordRow, threadsState, null))
        assertTrue(SpatialAssistantThreadsModel.canArchiveThread(ordRow, threadsState, null))
        assertTrue(SpatialAssistantThreadsModel.canDeleteThread(ordRow, threadsState, null))
    }

    @Test
    fun model_groupValidationColorsCompactionAndErrorClassification() {
        val existing = listOf(ConversationGroup("Work", "blue"))
        assertEquals(
            SpatialAssistantThreadsErrorKind.InvalidName,
            SpatialAssistantThreadsModel.validateNewGroupName("   ", existing),
        )
        assertEquals(
            SpatialAssistantThreadsErrorKind.Conflict,
            SpatialAssistantThreadsModel.validateNewGroupName("Work", existing),
        )
        // 32 emoji code points pass (even though UTF-16 length is 64); 33 code points fail.
        val thirtyTwoEmoji = "\uD83D\uDE80".repeat(32)
        val thirtyThreeEmoji = "\uD83D\uDE80".repeat(33)
        assertNull(SpatialAssistantThreadsModel.validateNewGroupName(thirtyTwoEmoji, existing))
        assertEquals(
            SpatialAssistantThreadsErrorKind.InvalidName,
            SpatialAssistantThreadsModel.validateNewGroupName(thirtyThreeEmoji, existing),
        )
        val full = (1..CONVERSATION_GROUPS_MAX).map { ConversationGroup("g$it", "blue") }
        assertEquals(
            SpatialAssistantThreadsErrorKind.GroupLimitReached,
            SpatialAssistantThreadsModel.validateNewGroupName("Extra", full),
        )

        // Red is reserved for errors and never selected as a group color.
        val normalizedRed = SpatialAssistantThreadsModel.normalizeGroupColor("red", existing)
        assertTrue(normalizedRed in ConversationGroupColors)
        assertFalse(normalizedRed == "red")
        ConversationGroupColors.forEach { c ->
            // Light & Dark swatch resolution returns distinct non-transparent colors.
            assertTrue(resolveConversationGroupColor(c, isDark = false).alpha == 1f)
            assertTrue(resolveConversationGroupColor(c, isDark = true).alpha == 1f)
        }

        // Compaction eligibility.
        assertTrue(SpatialAssistantThreadsModel.canCompactThread(assistantSession("s1")))
        assertFalse(SpatialAssistantThreadsModel.canCompactThread(assistantSession("s2", status = "working")))
        assertFalse(SpatialAssistantThreadsModel.canCompactThread(assistantSession("s3", starting = true)))
        assertFalse(
            SpatialAssistantThreadsModel.canCompactThread(
                assistantSession("s4", compaction = SessionCompaction(state = "running")),
            ),
        )
        assertFalse(SpatialAssistantThreadsModel.canCompactThread(assistantSession("s5", archived = true)))

        // Failure classification & secret redaction.
        assertEquals(
            SpatialAssistantThreadsErrorKind.MainChanged,
            SpatialAssistantThreadsModel.classifyFailure(AssistantRefused("main_changed", "Main moved")).first,
        )
        assertEquals(
            SpatialAssistantThreadsErrorKind.Busy,
            SpatialAssistantThreadsModel.classifyFailure(AssistantRefused("busy", "Answering")).first,
        )
        assertEquals(
            SpatialAssistantThreadsErrorKind.Compacting,
            SpatialAssistantThreadsModel.classifyFailure(AssistantRefused("compacting", "Running")).first,
        )
        assertEquals(
            SpatialAssistantThreadsErrorKind.Conflict,
            SpatialAssistantThreadsModel.classifyFailure(ConversationGroupConflictException("stale")).first,
        )
        assertEquals(
            SpatialAssistantThreadsErrorKind.NotFound,
            SpatialAssistantThreadsModel.classifyFailure(ConversationGroupNotFoundException("missing")).first,
        )
        assertEquals(
            SpatialAssistantThreadsErrorKind.Unconfirmed,
            SpatialAssistantThreadsModel.classifyFailure(ConversationGroupUnconfirmedException("doubt")).first,
        )
        val (kind, detail) = SpatialAssistantThreadsModel.classifyFailure(
            HubFailure(HubError.Server, "Rejected Bearer top-secret-token", status = 403, retryable = false),
        )
        assertEquals(SpatialAssistantThreadsErrorKind.Forbidden, kind)
        assertNotNull(detail)
        assertFalse(detail!!.contains("top-secret-token"))
        assertTrue(detail.contains("Bearer [redacted]"))
    }

    // ---- Wave 40 Live Coordinator Tests ----

    private class FakeAssistantManagement(
        var currentConfig: AssistantConfig,
        var archived: MutableList<Session> = mutableListOf(),
    ) : AssistantManagement {
        val managerCalls = mutableListOf<String?>()
        val calls = mutableListOf<String>()
        var lastSavedExpected: List<ConversationGroup>? = null
        var lastSetGroupExpected: List<ConversationGroup>? = null
        var lastRenameGroupExpected: List<ConversationGroup>? = null
        var lastMainExpect: String? = null
        var nextError: Throwable? = null
        var nextGroupAnswer: ConversationGroupAnswer? = null
        var nextConfigError: Throwable? = null
        var configGate: CompletableDeferred<Unit>? = null
        var archivedUnsupported: Boolean = false
        var activeManagerScope: String? = null

        override fun forManager(manager: String?): AssistantManagement {
            activeManagerScope = manager
            managerCalls += manager
            return this
        }

        override suspend fun warm() = Unit
        override suspend fun endConversation(session: SessionKey) = Unit
        override suspend fun tasks(): List<ScheduledTask> = emptyList()
        override suspend fun saveTask(task: ScheduledTask): ScheduledTask = task
        override suspend fun deleteTask(id: String) = Unit
        override suspend fun runTask(id: String): SessionKey = SessionKey("m1", "s1")
        override suspend fun freshTask(id: String): ScheduledTask = throw UnsupportedOperationException()
        override suspend fun runs(): List<Run> = emptyList()
        override suspend fun notes(): AssistantNotes = AssistantNotes()
        override suspend fun setNotes(text: String) = Unit
        override suspend fun memory(): List<MemoryFile> = emptyList()
        override suspend fun saveMemory(name: String, content: String) = Unit
        override suspend fun deleteMemory(name: String) = Unit

        override suspend fun config(): AssistantConfig {
            calls += "config"
            configGate?.await()
            nextConfigError?.let { nextConfigError = null; throw it }
            return currentConfig
        }

        override suspend fun archivedConversations(): List<Session> {
            calls += "archived"
            if (archivedUnsupported) {
                throw HubFailure(HubError.Server, "Not Found", status = 404, retryable = false)
            }
            return archived.toList()
        }

        override suspend fun renameConversation(session: SessionKey, title: String) {
            nextError?.let { nextError = null; throw it }
            calls += "rename:${session.sessionId}:$title"
        }

        override suspend fun pinConversation(session: SessionKey): ConversationPinReceipt {
            nextError?.let { nextError = null; throw it }
            calls += "pin:${session.sessionId}"
            currentConfig = currentConfig.copy(
                conversationPins = listOf(ConversationPin(session.sessionId, session.machineId)) +
                    currentConfig.conversationPins.filterNot { it.conversationId == session.sessionId },
            )
            return ConversationPinReceipt(conversationId = session.sessionId, pinned = true, changed = true)
        }

        override suspend fun unpinConversation(session: SessionKey): ConversationPinReceipt {
            nextError?.let { nextError = null; throw it }
            calls += "unpin:${session.sessionId}"
            currentConfig = currentConfig.copy(
                conversationPins = currentConfig.conversationPins.filterNot { it.conversationId == session.sessionId },
            )
            return ConversationPinReceipt(conversationId = session.sessionId, pinned = false, changed = true)
        }

        override suspend fun archiveConversation(session: SessionKey) {
            nextError?.let { nextError = null; throw it }
            calls += "archive:${session.sessionId}"
            archived.add(0, Session(machineId = session.machineId, sessionId = session.sessionId, assistant = true, archived = true))
        }

        override suspend fun unarchiveConversation(session: SessionKey) {
            nextError?.let { nextError = null; throw it }
            calls += "unarchive:${session.sessionId}"
            archived.removeAll { it.key == session }
        }

        override suspend fun compactConversation(session: SessionKey) {
            nextError?.let { nextError = null; throw it }
            calls += "compact:${session.sessionId}"
        }

        override suspend fun deleteConversation(session: SessionKey) {
            nextError?.let { nextError = null; throw it }
            calls += "delete:${session.sessionId}"
            archived.removeAll { it.key == session }
        }

        override suspend fun newMainConversation(carrySummary: Boolean, expect: String?): NewMainResult {
            nextError?.let { nextError = null; throw it }
            lastMainExpect = expect
            calls += "newMain:$carrySummary"
            currentConfig = currentConfig.copy(main = null)
            return NewMainResult(archived = expect.orEmpty(), carried = carrySummary)
        }

        override suspend fun clearMainConversation(expect: String?): String {
            nextError?.let { nextError = null; throw it }
            lastMainExpect = expect
            calls += "clearMain"
            currentConfig = currentConfig.copy(main = null)
            return expect.orEmpty()
        }

        var lastSavedGroups: List<ConversationGroup>? = null
        override suspend fun saveConversationGroups(
            groups: List<ConversationGroup>,
            expected: List<ConversationGroup>,
        ): ConversationGroupAnswer {
            nextError?.let { nextError = null; throw it }
            lastSavedGroups = groups
            lastSavedExpected = expected
            calls += "saveGroups:${groups.map { it.tag to it.color }}"
            val custom = nextGroupAnswer?.also { nextGroupAnswer = null }
            if (custom != null) return custom
            currentConfig = currentConfig.copy(
                conversationGroups = ConversationGroupsSetting(entries = groups, supported = true),
            )
            return ConversationGroupAnswer(ok = true, changed = true)
        }

        override suspend fun setConversationGroup(
            session: SessionKey,
            group: String,
            color: String?,
            expected: List<ConversationGroup>?,
        ): ConversationGroupAnswer {
            nextError?.let { nextError = null; throw it }
            lastSetGroupExpected = expected
            calls += "setGroup:${session.sessionId}:$group"
            return nextGroupAnswer?.also { nextGroupAnswer = null } ?: ConversationGroupAnswer(ok = true, changed = true)
        }

        override suspend fun renameConversationGroup(
            from: String,
            to: String,
            expected: List<ConversationGroup>?,
        ): ConversationGroupAnswer {
            nextError?.let { nextError = null; throw it }
            lastRenameGroupExpected = expected
            calls += "renameGroup:$from->$to"
            val custom = nextGroupAnswer?.also { nextGroupAnswer = null }
            if (custom != null) return custom
            val updated = currentConfig.conversationGroups.entries.orEmpty().map { g ->
                if (g.tag == from) g.copy(tag = to) else g
            }
            currentConfig = currentConfig.copy(
                conversationGroups = ConversationGroupsSetting(entries = updated, supported = true),
            )
            return ConversationGroupAnswer(ok = true, changed = true)
        }
    }

    @Test
    fun coordinator_liveOperationsPassOptimisticLocksRefuseProtectedAndAutoRefreshOnConflicts() = runTest {
        val dispatcher = StandardTestDispatcher(testScheduler)
        val scope = TestScope(dispatcher)
        val lock = Any()
        val mainKey = SessionKey("m1", "main-1")
        val sideKey = SessionKey("m1", "side-1")
        val archivedKey = SessionKey("m1", "arch-1")
        val initialGroups = listOf(
            ConversationGroup("Work", "blue"),
            ConversationGroup("Reading", "teal"),
        )
        val fakeApi = FakeAssistantManagement(
            currentConfig = AssistantConfig(
                main = "main-1",
                conversationPinsSupported = true,
                conversationPins = emptyList(),
                conversationGroups = ConversationGroupsSetting(entries = initialGroups, supported = true),
                conversationGroupsConditional = true,
            ),
            archived = mutableListOf(assistantSession("arch-1", archived = true)),
        )
        val state = MutableStateFlow(
            SpatialUiState(
                mainAssistantSessionId = "main-1",
                selectedAssistantSessionKey = mainKey,
                sessions = listOf(
                    assistantSession("main-1", title = "Main"),
                    assistantSession("side-1", title = "Side"),
                ),
            ),
        )
        var snapshotRefreshes = 0
        var hubGen = 3L
        val coordinator = SpatialAssistantThreadsCoordinator(
            hubStorageLock = lock,
            state = state,
            defaultScope = scope,
            currentGenLocked = { hubGen },
            activeScopeLocked = { scope },
            activeLiveConnectionLocked = { null },
            activeTokenLocked = { null },
            activeHubUrlLocked = { null },
            activeDemoHubLocked = { null },
            demoSessionOverrides = LinkedHashMap(),
            demoSyntheticItems = LinkedHashMap(),
            onRefreshLiveSnapshot = { snapshotRefreshes++ },
            ioDispatcher = dispatcher,
        ).apply { assistantManagementOverride = fakeApi }

        // 1. Refresh loads config + archived cleanly.
        coordinator.refresh(includeArchived = true, expectedHubGen = 3L)
        advanceUntilIdle()
        assertTrue(state.value.assistantThreads.loaded)
        assertEquals(2, state.value.assistantThreads.groups.size)
        assertEquals(1, state.value.assistantThreads.archivedSessions.size)

        // 2. Main thread refuses archive and delete BEFORE touching API or stranding busy.
        coordinator.archiveThread(mainKey, expectedHubGen = 3L)
        assertFalse(state.value.assistantThreads.busy)
        assertEquals(SpatialAssistantThreadsErrorKind.Refused, state.value.assistantThreads.feedbackErrorKind)
        coordinator.deleteThread(mainKey, expectedHubGen = 3L)
        assertFalse(state.value.assistantThreads.busy)
        assertEquals(SpatialAssistantThreadsErrorKind.Refused, state.value.assistantThreads.feedbackErrorKind)
        assertTrue(fakeApi.calls.none { it.startsWith("archive:") || it.startsWith("delete:") })

        // 3. Pin + Unpin + Rename + Compact + Set group pass exact wire params & expected groups.
        coordinator.togglePinThread(sideKey, expectedHubGen = 3L)
        advanceUntilIdle()
        assertEquals(listOf("side-1"), state.value.assistantThreads.pinnedIds)
        assertEquals(SpatialAssistantThreadsNoticeKind.Pinned, state.value.assistantThreads.feedbackKind)

        coordinator.togglePinThread(sideKey, expectedHubGen = 3L)
        advanceUntilIdle()
        assertTrue(state.value.assistantThreads.pinnedIds.isEmpty())
        assertEquals(SpatialAssistantThreadsNoticeKind.Unpinned, state.value.assistantThreads.feedbackKind)

        coordinator.renameThread(sideKey, "  Refined Notes  ", expectedHubGen = 3L)
        advanceUntilIdle()
        assertTrue("rename:side-1:Refined Notes" in fakeApi.calls)

        coordinator.compactThread(sideKey, expectedHubGen = 3L)
        advanceUntilIdle()
        assertTrue("compact:side-1" in fakeApi.calls)

        coordinator.setThreadGroup(sideKey, "Work", expectedHubGen = 3L)
        advanceUntilIdle()
        assertEquals(initialGroups, fakeApi.lastSetGroupExpected)
        assertTrue("setGroup:side-1:Work" in fakeApi.calls)

        // 4. Create, Rename, Reorder, Recolor, Delete groups all pass optimistic expectedGroups.
        coordinator.createGroup("Research", "purple", expectedHubGen = 3L)
        advanceUntilIdle()
        assertEquals(initialGroups, fakeApi.lastSavedExpected)
        assertEquals(listOf("Work", "Reading", "Research"), state.value.assistantThreads.groups.map { it.tag })

        val beforeRename = state.value.assistantThreads.expectedGroups
        coordinator.renameGroup("Research", "Deep Dive", expectedHubGen = 3L)
        advanceUntilIdle()
        assertEquals(beforeRename, fakeApi.lastRenameGroupExpected)
        assertEquals(listOf("Work", "Reading", "Deep Dive"), state.value.assistantThreads.groups.map { it.tag })

        coordinator.reorderGroup("Deep Dive", -1, expectedHubGen = 3L)
        advanceUntilIdle()
        assertEquals(listOf("Work", "Deep Dive", "Reading"), state.value.assistantThreads.groups.map { it.tag })

        coordinator.recolorGroup("Deep Dive", "orange", expectedHubGen = 3L)
        advanceUntilIdle()
        assertEquals("orange", state.value.assistantThreads.groups.first { it.tag == "Deep Dive" }.color)

        coordinator.deleteGroup("Deep Dive", expectedHubGen = 3L)
        advanceUntilIdle()
        assertEquals(listOf("Work", "Reading"), state.value.assistantThreads.groups.map { it.tag })

        // 5. 409 Conflict on group edit classifies Conflict and auto-refreshes server state.
        fakeApi.currentConfig = fakeApi.currentConfig.copy(
            conversationGroups = ConversationGroupsSetting(
                entries = listOf(ConversationGroup("Remote", "green")),
                supported = true,
            ),
        )
        fakeApi.nextError = ConversationGroupConflictException("group list changed")
        coordinator.createGroup("Local", "blue", expectedHubGen = 3L)
        advanceUntilIdle()
        assertEquals(SpatialAssistantThreadsErrorKind.Conflict, state.value.assistantThreads.feedbackErrorKind)
        assertEquals(listOf("Remote"), state.value.assistantThreads.groups.map { it.tag })

        // 6. Main rotation passes exact `expect` and clears mainAssistantSessionId when hub returns main=null.
        coordinator.startNewMainThread(carrySummary = true, expectedHubGen = 3L)
        advanceUntilIdle()
        assertEquals("main-1", fakeApi.lastMainExpect)
        assertNull(state.value.mainAssistantSessionId)
        assertEquals(SpatialAssistantThreadsNoticeKind.StartedNewMain, state.value.assistantThreads.feedbackKind)

        // 7. Unarchive & delete archived thread.
        coordinator.unarchiveThread(archivedKey, expectedHubGen = 3L)
        advanceUntilIdle()
        assertTrue(state.value.assistantThreads.archivedSessions.isEmpty())

        // 8. Stale hub generation is safely ignored.
        val callCountBeforeStale = fakeApi.calls.size
        coordinator.renameThread(sideKey, "Should ignore", expectedHubGen = 999L)
        advanceUntilIdle()
        assertEquals(callCountBeforeStale, fakeApi.calls.size)
        assertTrue(snapshotRefreshes > 0)
    }

    @Test
    fun coordinator_managerSwitchResetsFromNamedManagerBackToDefaultAndHandlesUnsupportedArchived() = runTest {
        val dispatcher = StandardTestDispatcher(testScheduler)
        val scope = TestScope(dispatcher)
        val lock = Any()
        val workSession = assistantSession("w1", manager = "work")
        val defaultSession = assistantSession("d1", manager = null)
        val fakeApi = FakeAssistantManagement(
            currentConfig = AssistantConfig(
                main = "w1",
                manager = "work",
                conversationGroups = ConversationGroupsSetting.Unsupported,
                conversationTagFilters = ConversationTagFilters(entries = listOf("Alpha"), supported = true),
            ),
        ).apply { archivedUnsupported = true }
        val state = MutableStateFlow(
            SpatialUiState(
                sessions = listOf(workSession, defaultSession),
                selectedAssistantSessionKey = workSession.key,
            ),
        )
        val coordinator = SpatialAssistantThreadsCoordinator(
            hubStorageLock = lock,
            state = state,
            defaultScope = scope,
            currentGenLocked = { 1L },
            activeScopeLocked = { scope },
            activeLiveConnectionLocked = { null },
            activeTokenLocked = { null },
            activeHubUrlLocked = { null },
            activeDemoHubLocked = { null },
            demoSessionOverrides = LinkedHashMap(),
            demoSyntheticItems = LinkedHashMap(),
            onRefreshLiveSnapshot = {},
            ioDispatcher = dispatcher,
        ).apply { assistantManagementOverride = fakeApi }

        // First refresh under manager "work" with 404 on archivedConversations.
        coordinator.refresh(includeArchived = true, expectedHubGen = 1L)
        advanceUntilIdle()
        assertEquals("work", fakeApi.managerCalls.last())
        assertFalse(state.value.assistantThreads.archivedSupported)
        assertTrue(state.value.assistantThreads.archivedLoaded)
        // Older hub without conditional groups still renders projected tag filters read-only.
        assertEquals(listOf("Alpha"), state.value.assistantThreads.groups.map { it.tag })
        assertFalse(state.value.assistantThreads.groupsEditable)

        // Switch activeAssistantSession back to default manager (manager = null) -> must pass null, NOT "work".
        state.value = state.value.copy(selectedAssistantSessionKey = defaultSession.key)
        fakeApi.currentConfig = AssistantConfig(main = "d1", manager = null)
        coordinator.refresh(includeArchived = false, expectedHubGen = 1L)
        advanceUntilIdle()
        assertNull(fakeApi.managerCalls.last())
    }

    @Test
    fun coordinator_demoModeMutationsPersistOverridesAndRotateMainCleanly() = runTest {
        val dispatcher = StandardTestDispatcher(testScheduler)
        val scope = TestScope(dispatcher)
        val lock = Any()
        val main = assistantSession("main-demo", title = "Main Demo")
        val side = assistantSession("side-demo", title = "Side Demo", tags = listOf("Work"))
        val archived = assistantSession("arch-demo", title = "Old Demo", archived = true)
        val demoState = SpatialAssistantThreadsModel.seedDemoState(
            hubGen = 2L,
            mainSessionId = main.sessionId,
            pinnedIds = listOf(side.sessionId),
            workGroupName = "Work",
            readingGroupName = "Reading",
            archivedSession = archived,
        )
        val state = MutableStateFlow(
            SpatialUiState(
                mainAssistantSessionId = main.sessionId,
                selectedAssistantSessionKey = side.key,
                sessions = listOf(main, side),
                assistantThreads = demoState,
            ),
        )
        val overrides = LinkedHashMap<SessionKey, Session>()
        val syntheticItems = LinkedHashMap<SessionKey, MutableList<Item>>()
        val coordinator = SpatialAssistantThreadsCoordinator(
            hubStorageLock = lock,
            state = state,
            defaultScope = scope,
            currentGenLocked = { 2L },
            activeScopeLocked = { scope },
            activeLiveConnectionLocked = { null },
            activeTokenLocked = { null },
            activeHubUrlLocked = { null },
            activeDemoHubLocked = { null },
            isDemoModeLocked = { true },
            demoSessionOverrides = overrides,
            demoSyntheticItems = syntheticItems,
            onRefreshLiveSnapshot = {},
            ioDispatcher = dispatcher,
            demoNewMainTitleProvider = { "Fresh Main" },
            idGenerator = { "12345678-aaaa-bbbb-cccc-000000000001" },
        )

        // Rename, group assign, group rename, compact, archive, unarchive, delete, and rotate main.
        coordinator.renameThread(side.key, "Renamed Side", expectedHubGen = 2L)
        advanceUntilIdle()
        assertEquals("Renamed Side", overrides[side.key]?.title)

        coordinator.setThreadGroup(side.key, "Reading", expectedHubGen = 2L)
        advanceUntilIdle()
        assertEquals(listOf("Reading"), overrides[side.key]?.tags)

        coordinator.renameGroup("Reading", "Study", expectedHubGen = 2L)
        advanceUntilIdle()
        assertEquals(listOf("Study"), overrides[side.key]?.tags)
        assertEquals(listOf("Work", "Study"), state.value.assistantThreads.groups.map { it.tag })

        coordinator.compactThread(side.key, expectedHubGen = 2L)
        advanceUntilIdle()
        assertEquals("done", overrides[side.key]?.compaction?.state)

        coordinator.archiveThread(side.key, expectedHubGen = 2L)
        advanceUntilIdle()
        assertTrue(overrides[side.key]?.archived == true)
        assertTrue(state.value.sessions.none { it.key == side.key })
        assertEquals(main.key, state.value.selectedAssistantSessionKey)

        coordinator.unarchiveThread(side.key, expectedHubGen = 2L)
        advanceUntilIdle()
        assertTrue(overrides[side.key]?.archived == false)
        assertTrue(state.value.sessions.any { it.key == side.key })

        coordinator.deleteThread(archived.key, expectedHubGen = 2L)
        advanceUntilIdle()
        assertTrue(overrides[archived.key]?.deleted == true)
        assertTrue(state.value.assistantThreads.archivedSessions.none { it.key == archived.key })

        coordinator.startNewMainThread(carrySummary = true, expectedHubGen = 2L)
        advanceUntilIdle()
        assertEquals("demo-main-12345678", state.value.mainAssistantSessionId)
        assertEquals("Fresh Main", state.value.sessions.first { it.sessionId == "demo-main-12345678" }.title)
        assertTrue(overrides[main.key]?.archived == true)
        assertTrue(syntheticItems[SessionKey("m1", "demo-main-12345678")]?.isNotEmpty() == true)
    }

    @Test
    fun opusAuditRegressions_conditionalWritePreservesRawExpectedRefreshFencesOkCheckManagerIsolationAnd502AutoRefresh() = runTest {
        val dispatcher = StandardTestDispatcher(testScheduler)
        val scope = TestScope(dispatcher)
        val lock = Any()

        // P2-2: Multi-manager isolation never leaks other managers' threads when target manager has zero active threads.
        val workArchived = assistantSession("w-arch", manager = "work", archived = true)
        val defaultActive = assistantSession("d-1", manager = null)
        val isolated = SpatialAssistantThreadsModel.activeThreads(
            sessions = listOf(workArchived, defaultActive),
            threadsState = SpatialAssistantThreadsState(),
            fallbackMainId = null,
            activeManager = "work",
        )
        assertTrue("Empty manager scope must not fall back to other managers' threads", isolated.isEmpty())

        // P3-13: On a non-orthogonal hub, an already-pinned leader can still be unpinned.
        val leaderState = SpatialAssistantThreadsState(
            pinsSupported = true,
            pinsOrthogonal = false,
            leaderIds = listOf("lead-1"),
            pinnedIds = listOf("lead-1"),
        )
        assertTrue(SpatialAssistantThreadsModel.canPinThread(assistantSession("lead-1"), leaderState, null))

        // P1-1: Conditional group write derives next payload from raw expectedGroups (no silent collapse of untrimmed/duplicate tag filters).
        val fakeApi = FakeAssistantManagement(
            currentConfig = AssistantConfig(
                main = "main-1",
                conversationGroups = ConversationGroupsSetting(entries = null, supported = true),
                conversationTagFilters = ConversationTagFilters(entries = listOf(" Work ", "Work", "Reading"), supported = true),
                conversationGroupsConditional = true,
            ),
        )
        val state = MutableStateFlow(
            SpatialUiState(
                mainAssistantSessionId = "main-1",
                sessions = listOf(assistantSession("main-1"), assistantSession("side-1")),
            ),
        )
        var snapshotRefreshes = 0
        val coordinator = SpatialAssistantThreadsCoordinator(
            hubStorageLock = lock,
            state = state,
            defaultScope = scope,
            currentGenLocked = { 1L },
            activeScopeLocked = { scope },
            activeLiveConnectionLocked = { null },
            activeTokenLocked = { null },
            activeHubUrlLocked = { null },
            activeDemoHubLocked = { null },
            demoSessionOverrides = LinkedHashMap(),
            demoSyntheticItems = LinkedHashMap(),
            onRefreshLiveSnapshot = { snapshotRefreshes++ },
            ioDispatcher = dispatcher,
        ).apply { assistantManagementOverride = fakeApi }

        coordinator.refresh(includeArchived = false, expectedHubGen = 1L)
        advanceUntilIdle()
        // Wave 40 Opus P3 N1: conditional hub with legacy untrimmed/duplicate tags exposes raw expectedGroups for editable UI 1:1 parity.
        assertTrue(state.value.assistantThreads.groupsEditable)
        assertEquals(listOf("Work", "Reading"), state.value.assistantThreads.groups.map { it.tag })
        assertEquals(listOf(" Work ", "Work", "Reading"), state.value.assistantThreads.expectedGroups.map { it.tag })

        coordinator.createGroup("Deep", "purple", expectedHubGen = 1L)
        advanceUntilIdle()
        assertEquals(listOf(" Work ", "Work", "Reading"), fakeApi.lastSavedExpected?.map { it.tag })
        assertEquals(listOf(" Work ", "Work", "Reading", "Deep"), fakeApi.lastSavedGroups?.map { it.tag })

        // P2-1: ConversationGroupAnswer(ok = false) reports Unconfirmed (not success) and triggers auto-refresh.
        val refreshesBeforeOkFalse = snapshotRefreshes
        fakeApi.nextGroupAnswer = ConversationGroupAnswer(ok = false, changed = false)
        coordinator.createGroup("Ignored", "orange", expectedHubGen = 1L)
        advanceUntilIdle()
        assertEquals(SpatialAssistantThreadsErrorKind.Unconfirmed, state.value.assistantThreads.feedbackErrorKind)
        assertNull(state.value.assistantThreads.feedbackKind)
        assertTrue(snapshotRefreshes > refreshesBeforeOkFalse)

        // P2-3: 502 Failed error on mutation triggers auto-refresh to prevent stale expectedGroups.
        val refreshesBefore502 = snapshotRefreshes
        fakeApi.nextError = HubFailure(HubError.Server, "Bad Gateway", status = 502, retryable = true)
        coordinator.createGroup("GatewayFail", "green", expectedHubGen = 1L)
        advanceUntilIdle()
        assertEquals(SpatialAssistantThreadsErrorKind.Failed, state.value.assistantThreads.feedbackErrorKind)
        assertTrue(snapshotRefreshes > refreshesBefore502)

        // P1-2: Stale in-flight refresh started before a mutation is cancelled/fenced and cannot overwrite post-mutation main/groups.
        val refreshGate = CompletableDeferred<Unit>()
        fakeApi.configGate = refreshGate
        coordinator.refresh(includeArchived = false, expectedHubGen = 1L)
        assertTrue(state.value.assistantThreads.loading)
        // Starting a mutation cancels the in-flight refresh and bumps refreshSeq.
        fakeApi.configGate = null
        coordinator.startNewMainThread(carrySummary = false, expectedHubGen = 1L)
        // Even if the old refresh gate completes now, it cannot revert mainAssistantSessionId back to "main-1".
        refreshGate.complete(Unit)
        advanceUntilIdle()
        assertNull(state.value.mainAssistantSessionId)
        assertEquals(SpatialAssistantThreadsNoticeKind.StartedNewMain, state.value.assistantThreads.feedbackKind)

        // Wave 40 Opus P3 N2: refresh requested while a mutation is active is deferred and executes upon completion.
        val deferredGate = CompletableDeferred<Unit>()
        fakeApi.configGate = deferredGate
        coordinator.createGroup("DeferredGrp", "blue", expectedHubGen = 1L)
        assertTrue(state.value.assistantThreads.busy)
        val callsBeforeDeferredRefresh = fakeApi.calls.size
        coordinator.refresh(includeArchived = true, expectedHubGen = 1L)
        assertEquals(callsBeforeDeferredRefresh, fakeApi.calls.size)
        deferredGate.complete(Unit)
        advanceUntilIdle()
        assertFalse(state.value.assistantThreads.busy)
        assertTrue(fakeApi.calls.drop(callsBeforeDeferredRefresh).contains("archived"))

        // Wave 40 Opus P3 N3 & N4: recovery refresh starts atomically and its failure preserves original mutation error banner.
        fakeApi.nextError = ConversationGroupConflictException("stale group list")
        fakeApi.nextConfigError = HubFailure(HubError.Server, "Network hiccup", status = 502, retryable = true)
        coordinator.createGroup("ConflictGrp", "teal", expectedHubGen = 1L)
        advanceUntilIdle()
        assertEquals(SpatialAssistantThreadsErrorKind.Conflict, state.value.assistantThreads.feedbackErrorKind)
        assertFalse(state.value.assistantThreads.loading)
        assertFalse(state.value.assistantThreads.busy)
    }

    @Test
    fun localeStrings_wave40KeysMatchAcrossEnZhJaWithoutRawHubJargon() {
        val resDir = locateResDir()
        val locales = listOf("values", "values-zh", "values-ja")
        val maps = locales.associateWith { folder ->
            parseStringsXml(File(resDir, "$folder/strings.xml"))
                .filterKeys { it.startsWith("spacepro_assistant_threads_") }
        }
        val enKeys = maps.getValue("values").keys
        assertTrue("Expected Wave 40 string keys in values/strings.xml", enKeys.size >= 70)
        for (locale in locales) {
            val map = maps.getValue(locale)
            assertEquals("Key mismatch in $locale", enKeys, map.keys)
            for ((k, v) in map) {
                assertTrue("Blank string $k in $locale", v.isNotBlank())
                assertFalse("Banned raw 'Hub' jargon in $locale/$k: $v", Regex("""\bHub\b""").containsMatchIn(v))
                assertFalse("Banned raw 'ハブ' jargon in $locale/$k: $v", v.contains("ハブ"))
            }
            // Verify placeholder parity against English.
            val placeholderRegex = Regex("""%\d+\$[sd]""")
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
