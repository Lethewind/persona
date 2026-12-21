package persona.spacepro

import java.io.File
import java.time.ZoneOffset
import javax.xml.parsers.DocumentBuilderFactory
import kotlinx.coroutines.CompletableDeferred
import kotlinx.coroutines.ExperimentalCoroutinesApi
import kotlinx.coroutines.flow.MutableStateFlow
import kotlinx.coroutines.flow.StateFlow
import kotlinx.coroutines.test.StandardTestDispatcher
import kotlinx.coroutines.test.TestScope
import kotlinx.coroutines.test.advanceTimeBy
import kotlinx.coroutines.test.advanceUntilIdle
import kotlinx.coroutines.test.runCurrent
import kotlinx.coroutines.test.runTest
import kotlinx.serialization.json.Json
import kotlinx.serialization.json.booleanOrNull
import kotlinx.serialization.json.contentOrNull
import kotlinx.serialization.json.jsonArray
import kotlinx.serialization.json.jsonObject
import kotlinx.serialization.json.jsonPrimitive
import org.junit.Assert.assertEquals
import org.junit.Assert.assertFalse
import org.junit.Assert.assertNotNull
import org.junit.Assert.assertNull
import org.junit.Assert.assertTrue
import org.junit.Test
import org.w3c.dom.Element
import persona.core.contracts.HeldAgentMessage
import persona.core.contracts.HubScope
import persona.core.contracts.Interaction
import persona.core.contracts.Item
import persona.core.contracts.ItemsResponse
import persona.core.contracts.Machine
import persona.core.contracts.QueueEdit
import persona.core.contracts.Resolution
import persona.core.contracts.Session
import persona.core.contracts.SessionCapabilities
import persona.core.contracts.SessionKey
import persona.core.contracts.UndeliveredBlocker
import persona.core.contracts.api.ChatAction
import persona.core.contracts.api.ChatActionResult
import persona.core.contracts.api.ChatActions
import persona.core.contracts.api.ChatTransport
import persona.core.contracts.api.ItemsQuery
import persona.core.contracts.api.MessageRequest
import persona.core.contracts.api.MessageTransport
import persona.core.contracts.api.MessageTransportResult
import persona.core.contracts.api.RewindFailure
import persona.core.contracts.api.RewindReason
import persona.core.contracts.api.RewindRestore
import persona.core.contracts.api.RewindResult
import persona.core.contracts.api.RewindTarget
import persona.core.hub.HubError
import persona.core.hub.HubFailure
import persona.spacepro.state.OptimisticStatus
import persona.spacepro.state.SpatialAppController
import persona.spacepro.state.SpatialExportVisualizationMeta
import persona.spacepro.state.SpatialQuotedReply
import persona.spacepro.state.SpatialTranscriptActionsModel
import persona.spacepro.state.SpatialTranscriptExportMeta
import persona.spacepro.state.SpatialTranscriptExportWords
import persona.spacepro.state.SpatialTranscriptMutationErrorKind
import persona.spacepro.state.SpatialTranscriptMutationNoticeKind
import persona.spacepro.state.SpatialTranscriptMutationsCoordinator
import persona.spacepro.state.SpatialTranscriptMutationsModel
import persona.spacepro.state.SpatialUiState
import persona.spacepro.state.SpatialUnreadTailTracker
import persona.spacepro.state.ToolStepSummary
import persona.spacepro.state.TranscriptRow

@OptIn(ExperimentalCoroutinesApi::class)
class SpaceProWave39TranscriptMutationsTest {

    private fun noOpMessageTransport() = object : MessageTransport {
        override val readyToSend: StateFlow<Boolean> = MutableStateFlow(true)
        override val supportsClientOps: Boolean = true
        override suspend fun send(request: MessageRequest) = MessageTransportResult.Accepted
    }

    private fun testAgentSession(
        sessionId: String = "s-1",
        status: String = "idle",
        queued: List<String>? = null,
        queuedRelayed: Int? = null,
        undelivered: List<HeldAgentMessage>? = null,
        canFork: Boolean = true,
        capabilities: SessionCapabilities? = SessionCapabilities(
            read = true,
            send = true,
            rewind = true,
            rewindCode = true,
            queueEdit = true,
            queueSendNow = true,
        ),
    ) = Session(
        machineId = "mac-1",
        sessionId = sessionId,
        title = "Network Tests",
        agent = "claude",
        paneId = "w1:p1",
        status = status,
        state = status,
        assistant = false,
        canFork = canFork,
        queued = queued,
        queuedRelayed = queuedRelayed,
        undelivered = undelivered,
        capabilities = capabilities,
    )

    // ---- Wave 38 ma-review & Opus P3 closure tests ----

    @Test
    fun wave38Closure_redactsPairingAndComputerLinks_retainsTruncationWarning_andWarnsPartialHistory() {
        val pairingText = "Pair via persona://pair?token=secret-pair-tok&host=hub.example.test or persona://link?sig=sig-secret-99"
        val redacted = SpatialTranscriptActionsModel.redactForClipboard(pairingText)
        assertFalse("pairing token must be redacted", redacted.contains("secret-pair-tok"))
        assertFalse("computer-link sig must be redacted", redacted.contains("sig-secret-99"))

        // Truncated message retains explicit unnumbered warning rather than pretending to be complete.
        val cutRow = TranscriptRow.MessageRow(
            stableId = "m-cut",
            itemId = "uuid1#0",
            isUser = false,
            text = "Summary prefix with persona://pair?token=leak1\n…（已截断，完整约 10 KB）",
            fullSize = 10_240,
        )
        val copied = SpatialTranscriptActionsModel.prepareCopyText(
            row = cutRow,
            truncatedNotice = "[Truncated by Persona server]",
        )
        assertFalse(copied.contains("leak1"))
        assertFalse(copied.contains("已截断"))
        assertTrue(copied.contains("Summary prefix"))
        assertTrue(copied.endsWith("[Truncated by Persona server]"))

        // Export emits partial-history warning with earliest UTC timestamp, ## headings, omits tool work (work_off),
        // newline-sanitizes title/agent, strips hub cut markers, and strictly obeys maxChars across surrogate boundaries.
        val md = SpatialTranscriptActionsModel.exportItemsMarkdown(
            items = listOf(
                Item(
                    id = "uuid1#0",
                    seq = 1,
                    role = "assistant",
                    kind = "text",
                    ts = "2026-12-20T16:01:28+08:00",
                    text = "Summary prefix with persona://pair?token=leak1\n…（已截断，完整约 10 KB）",
                    fullSize = 10_240,
                ),
                Item(
                    id = "tg-1#0",
                    seq = 2,
                    role = "assistant",
                    kind = "tool_use",
                    ts = "2026-12-20T16:02:00+08:00",
                    toolName = "bash\n`rm`",
                    toolUseId = "t1",
                ),
                Item(
                    id = "tg-2#0",
                    seq = 3,
                    role = "user",
                    kind = "tool_result",
                    ts = "2026-12-20T16:02:05+08:00",
                    toolUseId = "t1",
                    text = "SECRET_DETAIL_NEVER_EXPORT",
                ),
            ),
            meta = SpatialTranscriptExportMeta(
                title = "Title\nInjected",
                agent = "Bot\r\nInjected",
                exported = "2026-12-20 08:05",
            ),
            includeWork = false,
            partial = true,
        )
        assertTrue(md.startsWith("# Title Injected\n\n- Agent: Bot Injected\n- Exported: 2026-12-20 08:05\n\n> Some messages could not be read. Earliest retained message: 2026-12-20 08:01."))
        assertTrue(md.contains("## Bot Injected · 2026-12-20 08:01"))
        assertTrue(md.contains("_Some text was not included._"))
        assertFalse(md.contains("leak1"))
        assertFalse(md.contains("已截断"))
        assertFalse(md.contains("SECRET_DETAIL_NEVER_EXPORT"))
        assertFalse(md.contains("bash"))

        // Strict <= maxChars cap even at surrogate pair boundary
        val emojiLong = "x".repeat(95) + "\uD83D\uDE80" + "y".repeat(60)
        val capped = SpatialTranscriptActionsModel.exportItemsMarkdown(
            items = listOf(Item(id = "e1#0", seq = 1, role = "assistant", kind = "text", text = emojiLong)),
            meta = SpatialTranscriptExportMeta(title = "Cap", agent = "Claude"),
            maxChars = 120,
        )
        assertTrue("Export exceeded maxChars: ${capped.length}", capped.length <= 120)
        assertTrue(capped.endsWith("\n…\n"))
        val beforeNewline = capped[capped.length - 4]
        assertFalse(Character.isHighSurrogate(beforeNewline))

        // Timestamp rejects malformed dates gracefully and formats valid RFC3339 cleanly in explicit zone.
        assertEquals(
            "2026-12-20 16:01",
            SpatialTranscriptActionsModel.formatDisplayTimestamp("2026-12-20T16:01:28.281957Z", ZoneOffset.UTC),
        )
        assertEquals(
            "2026-99-99T99:99",
            SpatialTranscriptActionsModel.formatDisplayTimestamp("2026-99-99T99:99", ZoneOffset.UTC),
        )
    }

    @Test
    fun wave38OpusClosure_unreadTrackerOptimisticOnlyStillCountsFirstReply_andQuoteFailsClosedOnMissingSession() = runTest {
        val tracker = SpatialUnreadTailTracker()
        val key = SessionKey("m1", "s1")
        val optUser = TranscriptRow.MessageRow(
            stableId = "opt-1",
            isUser = true,
            text = "Hello",
            optimisticStatus = OptimisticStatus.Processing,
        )
        // Session starts with an optimistic row (not an empty projection).
        assertEquals(0, tracker.onUpdate(key, listOf(optUser), isPinnedToBottom = true))
        val firstReply = TranscriptRow.MessageRow(stableId = "a1", isUser = false, text = "Reply")
        // Reader scrolled up before reply arrives -> must count as 1 unread, NOT silently absorbed!
        assertEquals(1, tracker.onUpdate(key, listOf(optUser, firstReply), isPinnedToBottom = false))

        // insertQuoteIntoDraft fails closed when sessionKey does not exist in sessions.
        val scope = TestScope(StandardTestDispatcher(testScheduler))
        val controller = SpatialAppController(scope)
        val missingKey = SessionKey("mac-1", "does-not-exist")
        val quote = SpatialQuotedReply("r1", "Claude", "Excerpt")
        assertFalse(controller.insertQuoteIntoDraft(missingKey, quote))
        assertEquals("", controller.state.value.drafts[missingKey].orEmpty())
    }

    // ---- Wave 39 pure model tests ----

    @Test
    fun pureModel_queueGuard_forkGuard_andFailureClassification() {
        assertEquals(listOf(0, 2), SpatialTranscriptMutationsModel.keepIndicesRemoving(3, 1))
        assertEquals(emptyList<Int>(), SpatialTranscriptMutationsModel.keepIndicesRemoving(1, 0))
        assertNull(SpatialTranscriptMutationsModel.keepIndicesRemoving(2, 2))
        assertNull(SpatialTranscriptMutationsModel.keepIndicesRemoving(0, 0))

        val withRelayed = testAgentSession(queued = listOf("mine", "relayed"), queuedRelayed = 1)
        assertTrue(SpatialTranscriptMutationsModel.canRemoveQueuedAt(withRelayed, 0))
        assertFalse(SpatialTranscriptMutationsModel.canRemoveQueuedAt(withRelayed, 1))
        assertTrue(SpatialTranscriptMutationsModel.canSendQueuedNow(withRelayed))

        val forkableReply = TranscriptRow.MessageRow(stableId = "a1", itemId = "6f1c2a#1", isUser = false, text = "Done")
        val lineReply = TranscriptRow.MessageRow(stableId = "a2", itemId = "line4", isUser = false, text = "Done")
        val userRow = TranscriptRow.MessageRow(stableId = "u1", itemId = "6f1c2a#0", isUser = true, text = "Hi")
        assertTrue(SpatialTranscriptMutationsModel.canForkRow(withRelayed, forkableReply))
        assertFalse(SpatialTranscriptMutationsModel.canForkRow(withRelayed, lineReply))
        assertFalse(SpatialTranscriptMutationsModel.canForkRow(withRelayed, userRow))

        val (k1, d1) = SpatialTranscriptMutationsModel.classifyFailure(
            RewindFailure(RewindFailure.Reason.Refused, hubMessage = "Dialog open Bearer secret-tok", code = "dialog_open"),
        )
        assertEquals(SpatialTranscriptMutationErrorKind.Refused, k1)
        assertNotNull(d1)
        assertFalse(d1!!.contains("secret-tok"))
        assertTrue(d1.contains("Bearer [redacted]"))

        val (k2, _) = SpatialTranscriptMutationsModel.classifyFailure(HubFailure(HubError.Server, status = 403, message = "Forbidden"))
        assertEquals(SpatialTranscriptMutationErrorKind.NeedsFullDevice, k2)
        val (k3, _) = SpatialTranscriptMutationsModel.classifyFailure(HubFailure(HubError.Server, status = 404, message = "Not found"))
        assertEquals(SpatialTranscriptMutationErrorKind.HubUnsupported, k3)
        val (k4, _) = SpatialTranscriptMutationsModel.classifyFailure(HubFailure(HubError.Server, status = 409, code = "nothing_queued", message = "empty"))
        assertEquals(SpatialTranscriptMutationErrorKind.NothingQueued, k4)
    }

    // ---- Wave 39 live coordinator & protocol invariant tests ----

    @Test
    fun queueAndUndeliveredMutations_enforceHubGenFencingAndSerialization() = runTest {
        val scope = TestScope(StandardTestDispatcher(testScheduler))
        val controller = SpatialAppController(scope)
        val failedUndelivered = HeldAgentMessage(id = "u-fail", text = "Retry me", state = "failed")
        val bgUndelivered = HeldAgentMessage(
            id = "u-bg",
            text = "Bg blocked",
            state = "waiting",
            blocker = UndeliveredBlocker.BACKGROUND_TASKS,
        )
        val session = testAgentSession(
            queued = listOf("first queued", "second queued", "relayed note"),
            queuedRelayed = 1,
            undelivered = listOf(failedUndelivered, bgUndelivered),
        )
        val editQueueGate = CompletableDeferred<Unit>()
        val editQueueCalls = mutableListOf<List<Int>>()
        var sendNowCalls = 0
        val retriedIds = mutableListOf<String>()
        val deletedIds = mutableListOf<String>()
        val stoppedIds = mutableListOf<String>()

        controller.chatActionsOverrideForTest = object : ChatActions {
            override suspend fun isMuted(session: Session) = false
            override suspend fun execute(session: Session, action: ChatAction) = ChatActionResult.Done
            override suspend fun verify(session: Session, action: ChatAction) = ChatActionResult.Done
            override suspend fun editQueue(session: Session, keep: List<Int>): QueueEdit {
                editQueueCalls += keep
                editQueueGate.await()
                return QueueEdit(queue = listOf("first queued", "second queued"))
            }
            override suspend fun sendQueuedNow(session: Session) { sendNowCalls++ }
            override suspend fun retryUndelivered(session: Session, messageId: String) { retriedIds += messageId }
            override suspend fun deleteUndelivered(session: Session, messageId: String) { deletedIds += messageId }
            override suspend fun stopBackgroundAndSendUndelivered(session: Session, messageId: String) { stoppedIds += messageId }
        }
        controller.installLiveTransportsForTest(
            hubScope = HubScope("hub-1", "gen-1"),
            transport = noOpMessageTransport(),
            composer = null,
            sessions = listOf(session),
        )
        scope.advanceUntilIdle()
        val hubGen = controller.state.value.machineTelemetry.hubGeneration

        // Stale hubGen is fenced cleanly.
        controller.sendQueuedNow(session.key, expectedHubGen = hubGen + 77L)
        scope.advanceUntilIdle()
        assertEquals(0, sendNowCalls)

        // Start removeQueuedMessage (index 0 of 2 own queued -> keep = [1]); while in-flight, concurrent mutation is ignored.
        controller.removeQueuedMessage(session.key, removeIndex = 0, expectedHubGen = hubGen)
        scope.runCurrent()
        assertTrue(controller.state.value.transcriptMutationsBySession[session.key]?.busy == true)
        controller.sendQueuedNow(session.key, expectedHubGen = hubGen)
        scope.runCurrent()
        assertEquals(0, sendNowCalls)

        editQueueGate.complete(Unit)
        scope.advanceUntilIdle()
        assertEquals(listOf(listOf(1)), editQueueCalls)
        assertEquals(
            SpatialTranscriptMutationNoticeKind.QueueUpdated,
            controller.state.value.transcriptMutationsBySession[session.key]?.feedbackKind,
        )

        // Send now, retry undelivered, stop-background-and-send, delete undelivered.
        controller.sendQueuedNow(session.key, expectedHubGen = hubGen)
        scope.advanceUntilIdle()
        assertEquals(1, sendNowCalls)
        assertEquals(
            SpatialTranscriptMutationNoticeKind.QueueSentNow,
            controller.state.value.transcriptMutationsBySession[session.key]?.feedbackKind,
        )

        controller.retryUndeliveredMessage(session.key, "u-fail", expectedHubGen = hubGen)
        scope.advanceUntilIdle()
        assertEquals(listOf("u-fail"), retriedIds)

        controller.stopBackgroundAndSendUndelivered(session.key, "u-bg", expectedHubGen = hubGen)
        scope.advanceUntilIdle()
        assertEquals(listOf("u-bg"), stoppedIds)

        controller.deleteUndeliveredMessage(session.key, "u-fail", expectedHubGen = hubGen)
        scope.advanceUntilIdle()
        assertEquals(listOf("u-fail"), deletedIds)
    }

    @Test
    fun inPlaceEdit_phase2FailurePreservesSendOnlyRetry_neverReinvokesNonIdempotentRewind() = runTest {
        val scope = TestScope(StandardTestDispatcher(testScheduler))
        val controller = SpatialAppController(scope)
        val session = testAgentSession(status = "idle")
        val userItem = Item(id = "u-1#0", seq = 1, role = "user", kind = "text", text = "Original prompt")
        val replyItem = Item(id = "a-1#0", seq = 2, role = "assistant", kind = "text", text = "Original reply")
        val userRow = TranscriptRow.MessageRow(stableId = "u-1#0", itemId = "u-1#0", isUser = true, text = "Original prompt")

        var rewindCalls = 0
        var lastRewindTarget: RewindTarget? = null
        var lastRewindRestore: RewindRestore? = null
        val sentEdits = mutableListOf<Triple<String, String, String?>>()
        var failSendOnce = true
        val forkedItemIds = mutableListOf<String>()

        controller.chatActionsOverrideForTest = object : ChatActions {
            override suspend fun isMuted(session: Session) = false
            override suspend fun execute(session: Session, action: ChatAction) = ChatActionResult.Done
            override suspend fun verify(session: Session, action: ChatAction) = ChatActionResult.Done
            override suspend fun fork(session: Session, atItemId: String): String {
                forkedItemIds += atItemId
                return "s-forked-1"
            }
            override suspend fun rewind(session: Session, target: RewindTarget, restore: RewindRestore): RewindResult {
                rewindCalls++
                lastRewindTarget = target
                lastRewindRestore = restore
                return RewindResult(prompt = target.prompt, restore = restore.wire, branchGroupId = "grp-42")
            }
            override suspend fun sendEditedMessage(
                session: Session,
                text: String,
                clientMessageId: String,
                editGroupId: String?,
                reuseImagesFromItemId: String?,
                clearDraft: String?,
            ) {
                sentEdits += Triple(text, clientMessageId, editGroupId)
                if (failSendOnce) {
                    failSendOnce = false
                    throw HubFailure(HubError.NoNetwork, message = "Transient timeout")
                }
            }
        }
        val fakeChat = object : ChatTransport {
            override suspend fun machines(): List<Machine> = emptyList()
            override suspend fun sessions(): List<Session> = listOf(session)
            override suspend fun items(session: SessionKey, query: ItemsQuery): ItemsResponse =
                ItemsResponse(
                    items = listOf(userItem, replyItem),
                    history = "hist-v1",
                    fromSeq = 1,
                    toSeq = 2,
                    hasMore = false,
                )
            override suspend fun interactions(): List<Interaction> = emptyList()
            override suspend fun resolve(id: String, resolution: Resolution) = Unit
            override suspend fun fullItem(session: SessionKey, itemId: String): Item = userItem
            override suspend fun image(session: SessionKey, itemId: String): ByteArray = ByteArray(0)
        }
        controller.installLiveTransportsForTest(
            hubScope = HubScope("hub-1", "gen-1"),
            transport = noOpMessageTransport(),
            composer = null,
            sessions = listOf(session),
            chatTransport = fakeChat,
        )
        controller.retrySessionItems(session.key)
        scope.advanceUntilIdle()
        val hubGen = controller.state.value.machineTelemetry.hubGeneration

        // Phase 1 rewind(Edit) succeeds (sending expectedHistory optimistic lock!); Phase 2 fails -> pendingEditedSend saved!
        controller.editSessionMessageInPlace(session.key, userRow, "Updated prompt", expectedHubGen = hubGen)
        scope.advanceUntilIdle()
        assertEquals(1, rewindCalls)
        assertEquals(RewindReason.Edit, lastRewindTarget?.reason)
        assertEquals("hist-v1", lastRewindTarget?.expectedHistory)
        assertEquals(RewindRestore.Conversation, lastRewindRestore)
        assertEquals(1, sentEdits.size)
        val pending = controller.state.value.transcriptMutationsBySession[session.key]?.pendingEditedSend
        assertNotNull(pending)
        assertEquals("Updated prompt", pending?.text)
        assertEquals("grp-42", pending?.editGroupId)

        // P2-1 regression: attempting a second in-place edit while pendingEditedSend exists MUST NOT invoke rewind again!
        controller.editSessionMessageInPlace(session.key, userRow, "Second edit attempt while pending", expectedHubGen = hubGen)
        scope.advanceUntilIdle()
        assertEquals("Second edit while pending MUST NOT call rewind again!", 1, rewindCalls)
        assertEquals(1, sentEdits.size)
        assertEquals("Updated prompt", controller.state.value.transcriptMutationsBySession[session.key]?.pendingEditedSend?.text)

        // Retry send -> calls ONLY sendEditedMessage with the EXACT same clientMessageId, NEVER retries rewind!
        controller.retryPendingEditedMessageSend(session.key, expectedHubGen = hubGen)
        scope.advanceUntilIdle()
        assertEquals("rewind MUST NOT be called a second time!", 1, rewindCalls)
        assertEquals(2, sentEdits.size)
        assertEquals(sentEdits[0].second, sentEdits[1].second)
        assertEquals("grp-42", sentEdits[1].third)
        assertNull(controller.state.value.transcriptMutationsBySession[session.key]?.pendingEditedSend)
        assertEquals(
            SpatialTranscriptMutationNoticeKind.EditedMessage,
            controller.state.value.transcriptMutationsBySession[session.key]?.feedbackKind,
        )

        // F5 regression: calling retryPendingEditedMessageSend again with no pending edit MUST NOT strand busy = true!
        controller.retryPendingEditedMessageSend(session.key, expectedHubGen = hubGen)
        scope.advanceUntilIdle()
        assertFalse(controller.state.value.transcriptMutationsBySession[session.key]?.busy == true)
        assertEquals(2, sentEdits.size)

        // Standalone 2-step rewind with CodeAndConversation + expectedHistory + Fork on assistant turn (reject user turn!)
        controller.rewindSessionToMessage(session.key, userRow, RewindRestore.CodeAndConversation, expectedHubGen = hubGen)
        scope.advanceUntilIdle()
        assertEquals(2, rewindCalls)
        assertEquals(RewindReason.Rewind, lastRewindTarget?.reason)
        assertEquals("hist-v1", lastRewindTarget?.expectedHistory)
        assertEquals(RewindRestore.CodeAndConversation, lastRewindRestore)

        // F1 rewind_mismatch classification check
        assertEquals(
            SpatialTranscriptMutationErrorKind.RewindMismatch,
            SpatialTranscriptMutationsModel.classifyFailure(
                RewindFailure(RewindFailure.Reason.Refused, code = "rewind_mismatch", hubMessage = "history drifted"),
            ).first,
        )

        controller.forkSessionAtItem(session.key, "u-1#0", expectedHubGen = hubGen)
        scope.advanceUntilIdle()
        assertTrue("Forking a user item must be refused", forkedItemIds.isEmpty())

        controller.forkSessionAtItem(session.key, "a-1#0", expectedHubGen = hubGen)
        scope.advanceUntilIdle()
        assertEquals(listOf("a-1#0"), forkedItemIds)
        assertEquals(
            SpatialTranscriptMutationNoticeKind.ForkedSession,
            controller.state.value.transcriptMutationsBySession[session.key]?.feedbackKind,
        )
    }

    @Test
    fun legacyTerminalClaudeEdit_waitsSettleWindow_andPersistsClearDraftAcrossPhase2Retry() = runTest {
        val dispatcher = StandardTestDispatcher(testScheduler)
        val scope = TestScope(dispatcher)
        val controller = SpatialAppController(scope)
        // Legacy terminal Claude node: non-assistant, capabilities == null (rewind capability not declared).
        val legacySession = testAgentSession(capabilities = null)
        val userItem = Item(id = "u-1#0", seq = 1, role = "user", kind = "text", text = "Original prompt")
        val replyItem = Item(id = "a-1#0", seq = 2, role = "assistant", kind = "text", text = "Old reply")
        val userRow = TranscriptRow.MessageRow(stableId = "u-1#0", itemId = "u-1#0", isUser = true, text = "Original prompt")

        var rewindCalls = 0
        val receivedClearDrafts = mutableListOf<String?>()
        var failSendOnce = true
        controller.chatActionsOverrideForTest = object : ChatActions {
            override suspend fun isMuted(session: Session): Boolean = false
            override suspend fun execute(session: Session, action: ChatAction): ChatActionResult = ChatActionResult.Done
            override suspend fun verify(session: Session, action: ChatAction): ChatActionResult = ChatActionResult.Done
            override suspend fun editQueue(session: Session, keep: List<Int>): QueueEdit = QueueEdit()
            override suspend fun sendQueuedNow(session: Session) = Unit
            override suspend fun retryUndelivered(session: Session, messageId: String) = Unit
            override suspend fun deleteUndelivered(session: Session, messageId: String) = Unit
            override suspend fun stopBackgroundAndSendUndelivered(session: Session, messageId: String) = Unit
            override suspend fun fork(session: Session, atItemId: String): String = ""
            override suspend fun rewind(session: Session, target: RewindTarget, restore: RewindRestore): RewindResult {
                rewindCalls++
                return RewindResult(inputCleared = false, branchGroupId = "legacy-grp")
            }
            override suspend fun sendEditedMessage(
                session: Session,
                text: String,
                clientMessageId: String,
                editGroupId: String?,
                reuseImagesFromItemId: String?,
                clearDraft: String?,
            ) {
                receivedClearDrafts += clearDraft
                if (failSendOnce) {
                    failSendOnce = false
                    throw HubFailure(HubError.NoNetwork, message = "Transient network blip")
                }
            }
        }
        val fakeChat = object : ChatTransport {
            override suspend fun machines(): List<Machine> = emptyList()
            override suspend fun sessions(): List<Session> = listOf(legacySession)
            override suspend fun items(session: SessionKey, query: ItemsQuery): ItemsResponse =
                ItemsResponse(items = listOf(userItem, replyItem), history = "hist-legacy", fromSeq = 1, toSeq = 2, hasMore = false)
            override suspend fun interactions(): List<Interaction> = emptyList()
            override suspend fun resolve(id: String, resolution: Resolution) = Unit
            override suspend fun fullItem(session: SessionKey, itemId: String): Item = userItem
            override suspend fun image(session: SessionKey, itemId: String): ByteArray = ByteArray(0)
        }
        controller.installLiveTransportsForTest(
            hubScope = HubScope("hub-1", "gen-1"),
            transport = noOpMessageTransport(),
            composer = null,
            sessions = listOf(legacySession),
            chatTransport = fakeChat,
        )
        controller.retrySessionItems(legacySession.key)
        scope.advanceUntilIdle()
        val hubGen = controller.state.value.machineTelemetry.hubGeneration

        controller.editSessionMessageInPlace(legacySession.key, userRow, "Revised prompt", expectedHubGen = hubGen)
        scope.advanceTimeBy(1_000L)
        scope.runCurrent()
        assertEquals(1, rewindCalls)
        assertTrue("Legacy terminal Claude must wait 1500ms settle window before Phase-2 send", receivedClearDrafts.isEmpty())

        scope.advanceTimeBy(600L)
        scope.advanceUntilIdle()
        assertEquals(listOf("Original prompt"), receivedClearDrafts)
        val pending = controller.state.value.transcriptMutationsBySession[legacySession.key]?.pendingEditedSend
        assertEquals("Original prompt", pending?.clearDraft)

        controller.retryPendingEditedMessageSend(legacySession.key, expectedHubGen = hubGen)
        scope.advanceUntilIdle()
        assertEquals("Retry must never re-invoke rewind", 1, rewindCalls)
        assertEquals(listOf("Original prompt", "Original prompt"), receivedClearDrafts)
        assertNull(controller.state.value.transcriptMutationsBySession[legacySession.key]?.pendingEditedSend)
    }

    @Test
    fun productionVisualizationMetaRecovery_andLegacyCompactionRecoveryStripping() = runTest {
        val dispatcher = StandardTestDispatcher(testScheduler)
        val scope = TestScope(dispatcher)
        val controller = SpatialAppController(scope)
        val session = testAgentSession()
        controller.installLiveTransportsForTest(
            hubScope = HubScope("hub-1", "gen-1"),
            transport = noOpMessageTransport(),
            composer = null,
            sessions = listOf(session),
        )
        val hubGen = controller.state.value.machineTelemetry.hubGeneration

        // F2: Item.serializer() normalizes kind="visualization" to "unknown" and drops visualization payload;
        // controller.loadExportVisualizationMeta recovers titles/filenames cleanly from raw /items JSON.
        val rawItemsJson = """
            {
              "items": [
                {
                  "id": "u20#0",
                  "seq": 20,
                  "role": "assistant",
                  "kind": "visualization",
                  "ts": "2026-11-14T10:10:00Z",
                  "visualization": { "path": "/home/u/.codex/vis/sales.html", "title": "Quarterly sales" }
                },
                {
                  "id": "u21#0",
                  "seq": 21,
                  "role": "assistant",
                  "kind": "visualization",
                  "ts": "2026-11-14T10:11:00Z",
                  "visualization": { "path": "/home/u/.codex/vis/chart.html" }
                }
              ]
            }
        """.trimIndent()
        val lenient = Json { ignoreUnknownKeys = true }
        val decodedItems = lenient.parseToJsonElement(rawItemsJson).jsonObject["items"]!!.jsonArray.map {
            lenient.decodeFromJsonElement(Item.serializer(), it)
        }
        assertEquals("unknown", decodedItems[0].kind)

        var fetchCalls = 0
        controller.rawItemsJsonFetcherOverrideForTest = { _, fromSeq, throughSeq ->
            fetchCalls++
            assertEquals(20, fromSeq)
            assertEquals(21, throughSeq)
            rawItemsJson
        }

        // Ordinary items without unknown/visualization make ZERO extra fetches.
        val plainMeta = controller.loadExportVisualizationMeta(
            session.key,
            listOf(Item(id = "p1#0", seq = 1, role = "user", kind = "text", text = "Hi")),
            expectedHubGen = hubGen,
        )
        assertTrue(plainMeta.isEmpty())
        assertEquals(0, fetchCalls)

        // Unknown/visualization items recover exact visualization titles & filenames for export.
        val recovered = controller.loadExportVisualizationMeta(session.key, decodedItems, expectedHubGen = hubGen)
        assertEquals(1, fetchCalls)
        val exported = SpatialTranscriptActionsModel.exportItemsMarkdown(
            items = decodedItems,
            meta = SpatialTranscriptExportMeta(title = "Viz", agent = "Claude Code", exported = "2026-11-14 18:00"),
            visualizationMetaByItemId = recovered,
        )
        assertTrue(exported.contains("_[Visualization: Quarterly sales]_"))
        assertTrue(exported.contains("_[Visualization: chart.html]_"))

        // F3: Strip BOTH canonical and legacy compaction-recovery blocks, preserving normal user quotes with url.
        val legacyText = buildString {
            append("""<persona-context kind="compaction-recovery">canonical secret</persona-context>""")
            append("""<persona-context kind='compaction-recovery'>single-quoted secret</persona-context>""")
            append("""<persona-context kind="context" checkpoint="cp-1" title="Compaction recovery">en legacy</persona-context>""")
            append("""<persona-context checkpoint="cp-2" title="压缩恢复块">zh legacy</persona-context>""")
            append("""<persona-context checkpoint="cp-3" title="圧縮後の復元">ja legacy</persona-context>""")
            append("""<persona-context checkpoint="cp-4">untitled legacy</persona-context>""")
            append("""<persona-context kind="context" checkpoint="cp-5" url="https://example.com">Keep quote</persona-context>""")
            append("\nActual user prompt")
        }
        val exportedLegacy = SpatialTranscriptActionsModel.exportItemsMarkdown(
            items = listOf(Item(id = "u-ctx#0", seq = 1, role = "user", kind = "text", ts = "2026-11-14T10:01:00Z", text = legacyText)),
            meta = SpatialTranscriptExportMeta(title = "Ctx", agent = "Claude"),
        )
        assertFalse(exportedLegacy.contains("canonical secret"))
        assertFalse(exportedLegacy.contains("single-quoted secret"))
        assertFalse(exportedLegacy.contains("en legacy"))
        assertFalse(exportedLegacy.contains("zh legacy"))
        assertFalse(exportedLegacy.contains("ja legacy"))
        assertFalse(exportedLegacy.contains("untitled legacy"))
        assertTrue(exportedLegacy.contains("Keep quote"))
        assertTrue(exportedLegacy.contains("Actual user prompt"))
    }

    @Test
    fun canonicalChatExport_matchesAllFiveSpecFixturesByteForByte_andRedactsSecretsInUtc() {
        val fixtureFile = listOf(
            File("../../spec/fixtures/chat-export/cases.json"),
            File("../spec/fixtures/chat-export/cases.json"),
            File("spec/fixtures/chat-export/cases.json"),
        ).firstOrNull(File::exists)
        assertNotNull("Expected spec/fixtures/chat-export/cases.json in repo", fixtureFile)

        val lenientJson = Json { ignoreUnknownKeys = true }
        val root = lenientJson.parseToJsonElement(fixtureFile!!.readText()).jsonObject
        val wordsObj = root["words"]!!.jsonObject
        val fromTmpl = wordsObj["from"]!!.jsonPrimitive.content
        val cutTmpl = wordsObj["cut"]!!.jsonPrimitive.content
        val partialTmpl = wordsObj["partial"]!!.jsonPrimitive.content
        val words = SpatialTranscriptExportWords(
            you = wordsObj["you"]!!.jsonPrimitive.content,
            persona = wordsObj["persona"]!!.jsonPrimitive.content,
            from = { name -> fromTmpl.replace("{name}", name) },
            computer = wordsObj["computer"]!!.jsonPrimitive.content,
            folder = wordsObj["folder"]!!.jsonPrimitive.content,
            agent = wordsObj["agent"]!!.jsonPrimitive.content,
            exported = wordsObj["exported"]!!.jsonPrimitive.content,
            thinking = wordsObj["thinking"]!!.jsonPrimitive.content,
            input = wordsObj["input"]!!.jsonPrimitive.content,
            result = wordsObj["result"]!!.jsonPrimitive.content,
            error = wordsObj["error"]!!.jsonPrimitive.content,
            image = wordsObj["image"]!!.jsonPrimitive.content,
            visualization = wordsObj["visualization"]!!.jsonPrimitive.content,
            cut = { n -> cutTmpl.replace("{n}", n.toString()) },
            cutUnknown = wordsObj["cutUnknown"]!!.jsonPrimitive.content,
            partial = { from -> partialTmpl.replace("{from}", from) },
        )
        val metaObj = root["meta"]!!.jsonObject
        val meta = SpatialTranscriptExportMeta(
            title = metaObj["title"]!!.jsonPrimitive.content,
            agent = metaObj["agent"]!!.jsonPrimitive.content,
            computer = metaObj["computer"]?.jsonPrimitive?.contentOrNull,
            folder = metaObj["folder"]?.jsonPrimitive?.contentOrNull,
            exported = metaObj["exported"]!!.jsonPrimitive.content,
        )

        val cases = root["cases"]!!.jsonArray
        assertEquals("Expected 5 canonical chat-export cases", 5, cases.size)
        for (caseEl in cases) {
            val c = caseEl.jsonObject
            val caseName = c["name"]!!.jsonPrimitive.content
            val work = c["work"]!!.jsonPrimitive.booleanOrNull == true
            val partial = c["partial"]!!.jsonPrimitive.booleanOrNull == true
            val expectedMarkdown = c["markdown"]!!.jsonPrimitive.content
            val rawItemsArray = c["items"]!!.jsonArray
            val items = ArrayList<Item>(rawItemsArray.size)
            val vizMeta = HashMap<String, SpatialExportVisualizationMeta>()
            for (itemEl in rawItemsArray) {
                val obj = itemEl.jsonObject
                val decoded = lenientJson.decodeFromJsonElement(Item.serializer(), obj)
                items += decoded
                obj["visualization"]?.jsonObject?.let { viz ->
                    vizMeta[decoded.id] = SpatialExportVisualizationMeta(
                        title = viz["title"]?.jsonPrimitive?.contentOrNull,
                        path = viz["path"]?.jsonPrimitive?.contentOrNull,
                    )
                }
            }
            val actual = SpatialTranscriptActionsModel.exportItemsMarkdown(
                items = items,
                meta = meta,
                words = words,
                includeWork = work,
                partial = partial,
                visualizationMetaByItemId = vizMeta,
            )
            assertEquals("Canonical chat-export mismatch on case '$caseName'", expectedMarkdown, actual)
        }

        // Verify UTC conversion on non-UTC offsets + pairing-link & Bearer redaction inside exportItemsMarkdown.
        val secretItems = listOf(
            Item(
                id = "sec-1#0",
                seq = 1,
                ts = "2026-11-14T18:01:00+08:00",
                role = "user",
                kind = "text",
                text = "Connect via persona://pair?token=topsecret99 with Bearer abc-xyz",
            ),
        )
        val secretExport = SpatialTranscriptActionsModel.exportItemsMarkdown(
            items = secretItems,
            meta = SpatialTranscriptExportMeta(title = "Sec", agent = "Claude", exported = "2026-11-14 18:00"),
        )
        assertTrue(secretExport.contains("## You · 2026-11-14 10:01"))
        assertFalse(secretExport.contains("topsecret99"))
        assertFalse(secretExport.contains("abc-xyz"))
    }

    @Test
    fun staleQueueIndex_andCoordinatorRefusals_leaveRemoteAndDemoStateIntact() = runTest {
        val dispatcher = StandardTestDispatcher(testScheduler)
        val scope = TestScope(dispatcher)
        val controller = SpatialAppController(scope)
        val session = testAgentSession(
            queued = listOf("own-0", "relayed-1"),
            queuedRelayed = 1,
            capabilities = SessionCapabilities(read = true, send = true, queueEdit = true),
        )
        var editQueueCalls = 0
        controller.chatActionsOverrideForTest = object : ChatActions {
            override suspend fun isMuted(session: Session): Boolean = false
            override suspend fun execute(session: Session, action: ChatAction): ChatActionResult = ChatActionResult.Done
            override suspend fun verify(session: Session, action: ChatAction): ChatActionResult = ChatActionResult.Done
            override suspend fun editQueue(session: Session, keep: List<Int>): QueueEdit {
                editQueueCalls++
                return QueueEdit()
            }
            override suspend fun sendQueuedNow(session: Session) = Unit
            override suspend fun retryUndelivered(session: Session, messageId: String) = Unit
            override suspend fun deleteUndelivered(session: Session, messageId: String) = Unit
            override suspend fun stopBackgroundAndSendUndelivered(session: Session, messageId: String) = Unit
            override suspend fun fork(session: Session, atItemId: String): String = ""
            override suspend fun rewind(session: Session, target: RewindTarget, restore: RewindRestore) = RewindResult()
            override suspend fun sendEditedMessage(
                session: Session,
                text: String,
                clientMessageId: String,
                editGroupId: String?,
                reuseImagesFromItemId: String?,
                clearDraft: String?,
            ) = Unit
        }
        controller.installLiveTransportsForTest(
            hubScope = HubScope("hub-1", "gen-1"),
            transport = noOpMessageTransport(),
            composer = null,
            sessions = listOf(session),
        )
        val hubGen = controller.state.value.machineTelemetry.hubGeneration

        // Stale / relayed indices must be refused without touching editQueue.
        controller.removeQueuedMessage(session.key, removeIndex = 1, expectedHubGen = hubGen)
        scope.advanceUntilIdle()
        controller.removeQueuedMessage(session.key, removeIndex = 5, expectedHubGen = hubGen)
        scope.advanceUntilIdle()
        assertEquals(0, editQueueCalls)
        assertEquals(
            SpatialTranscriptMutationErrorKind.Refused,
            controller.state.value.transcriptMutationsBySession[session.key]?.feedbackErrorKind,
        )

        // Direct coordinator verification: fork rejects missing itemId and user item even if UI guard bypassed.
        val demoLock = Any()
        val demoOverrides = LinkedHashMap<SessionKey, Session>()
        val demoSynth = LinkedHashMap<SessionKey, MutableList<Item>>()
        val userItem = Item(id = "u-1#0", seq = 1, role = "user", kind = "text", text = "Hello")
        val replyItem = Item(id = "a-1#0", seq = 2, role = "assistant", kind = "text", text = "World")
        val flow = MutableStateFlow(
            SpatialUiState(
                sessions = listOf(session),
                itemsBySession = mapOf(session.key to listOf(userItem, replyItem)),
            ),
        )
        var openedFork: SessionKey? = null
        val coord = SpatialTranscriptMutationsCoordinator(
            hubStorageLock = demoLock,
            state = flow,
            defaultScope = scope,
            currentGenLocked = { 1L },
            activeScopeLocked = { scope },
            activeLiveConnectionLocked = { null },
            activeDemoHubLocked = { null },
            onRefreshSessionsAndItems = { _, _ -> },
            onOpenForkedSession = { k, _ -> openedFork = k },
            demoSessionOverrides = demoOverrides,
            demoSyntheticItems = demoSynth,
            demoBranchTitleFormatter = { t -> "$t [branch]" },
        )
        coord.forkAtItem(session.key, "missing#0", expectedHubGen = 1L)
        scope.advanceUntilIdle()
        assertNull(openedFork)
        assertEquals(
            SpatialTranscriptMutationErrorKind.Refused,
            flow.value.transcriptMutationsBySession[session.key]?.feedbackErrorKind,
        )
    }

    @Test
    fun wave39Strings_exactTrilingualAndPlaceholderParity() {
        val requiredKeys = setOf(
            "spacepro_chat_copy_clip_label",
            "spacepro_chat_export_clip_label",
            "spacepro_chat_export_partial_warning",
            "spacepro_chat_export_partial_from",
            "spacepro_chat_export_truncated_warning",
            "spacepro_chat_export_agent_label",
            "spacepro_chat_export_computer_label",
            "spacepro_chat_export_folder_label",
            "spacepro_chat_export_exported_label",
            "spacepro_chat_export_persona_label",
            "spacepro_chat_export_from_label",
            "spacepro_chat_export_image_label",
            "spacepro_chat_export_visualization_label",
            "spacepro_chat_export_thinking_label",
            "spacepro_chat_export_input_label",
            "spacepro_chat_export_result_label",
            "spacepro_chat_export_error_label",
            "spacepro_chat_export_cut_known",
            "spacepro_file_preview_copy_clip_label",
            "spacepro_transcript_branch_title_fmt",
            "spacepro_transcript_partial_history_notice",
            "spacepro_transcript_queued_title",
            "spacepro_transcript_send_now_cta",
            "spacepro_transcript_queued_relayed_badge",
            "spacepro_transcript_queue_remove_cta",
            "spacepro_transcript_undelivered_title",
            "spacepro_transcript_undelivered_failed",
            "spacepro_transcript_undelivered_bg_blocked",
            "spacepro_transcript_undelivered_queued",
            "spacepro_transcript_undelivered_waiting",
            "spacepro_transcript_stop_bg_and_send",
            "spacepro_transcript_undelivered_delete_cta",
            "spacepro_transcript_undelivered_confirm_delete",
            "spacepro_transcript_branch_cta",
            "spacepro_transcript_edit_cta",
            "spacepro_transcript_edit_placeholder",
            "spacepro_transcript_edit_save",
            "spacepro_transcript_rewind_cta",
            "spacepro_transcript_rewind_confirm_desc",
            "spacepro_transcript_rewind_conv_only",
            "spacepro_transcript_rewind_code_and_conv",
            "spacepro_transcript_rewind_confirm_cta",
            "spacepro_transcript_edit_send_retry_title",
            "spacepro_transcript_edit_send_retry_body",
            "spacepro_transcript_edit_retry_send_cta",
            "spacepro_transcript_err_unsupported",
            "spacepro_transcript_err_full_device",
            "spacepro_transcript_err_nothing_queued",
            "spacepro_transcript_err_node_outdated",
            "spacepro_transcript_err_rewind_mismatch",
            "spacepro_transcript_err_refused",
            "spacepro_transcript_err_failed",
            "spacepro_transcript_notice_queue_updated",
            "spacepro_transcript_notice_queue_sent_now",
            "spacepro_transcript_notice_undelivered_retried",
            "spacepro_transcript_notice_undelivered_deleted",
            "spacepro_transcript_notice_undelivered_stopped_sent",
            "spacepro_transcript_notice_forked",
            "spacepro_transcript_notice_rewound",
            "spacepro_transcript_notice_rewound_code",
            "spacepro_transcript_notice_edited",
            "spacepro_demo_queued_prompt",
            "spacepro_demo_undelivered_prompt",
            "spacepro_demo_undelivered_error",
        )
        val resRoot = listOf(
            File("src/main/res"),
            File("spacepro/src/main/res"),
            File("android/spacepro/src/main/res"),
        ).firstOrNull(File::isDirectory)
        assertNotNull("Could not locate android/spacepro/src/main/res", resRoot)
        requireNotNull(resRoot)

        val placeholderRegex = Regex("""%\d+\$[sd]""")
        fun parseLocale(dirName: String): Map<String, String> {
            val file = File(resRoot, "$dirName/strings.xml")
            assertTrue("Missing ${file.path}", file.isFile)
            val doc = DocumentBuilderFactory.newInstance().newDocumentBuilder().parse(file)
            val nodes = doc.getElementsByTagName("string")
            val out = LinkedHashMap<String, String>()
            for (i in 0 until nodes.length) {
                val el = nodes.item(i) as Element
                val name = el.getAttribute("name")
                if (name in requiredKeys) {
                    out[name] = el.textContent
                }
            }
            return out
        }

        val en = parseLocale("values")
        val zh = parseLocale("values-zh")
        val ja = parseLocale("values-ja")

        assertEquals(requiredKeys, en.keys)
        assertEquals(requiredKeys, zh.keys)
        assertEquals(requiredKeys, ja.keys)

        for (key in requiredKeys) {
            val enText = en.getValue(key)
            val zhText = zh.getValue(key)
            val jaText = ja.getValue(key)
            assertTrue("Blank en value for $key", enText.isNotBlank())
            assertTrue("Blank zh value for $key", zhText.isNotBlank())
            assertTrue("Blank ja value for $key", jaText.isNotBlank())
            val enPh = placeholderRegex.findAll(enText).map { it.value }.toList()
            val zhPh = placeholderRegex.findAll(zhText).map { it.value }.toList()
            val jaPh = placeholderRegex.findAll(jaText).map { it.value }.toList()
            assertEquals("zh placeholder mismatch for $key", enPh, zhPh)
            assertEquals("ja placeholder mismatch for $key", enPh, jaPh)
        }
    }
}
