package persona.spacepro

import java.io.File
import java.util.concurrent.CopyOnWriteArrayList
import java.util.concurrent.CountDownLatch
import java.util.concurrent.TimeUnit
import java.util.concurrent.atomic.AtomicInteger
import java.util.concurrent.atomic.AtomicLong
import javax.xml.parsers.DocumentBuilderFactory
import kotlinx.coroutines.CompletableDeferred
import kotlinx.coroutines.CoroutineScope
import kotlinx.coroutines.Dispatchers
import kotlinx.coroutines.SupervisorJob
import kotlinx.coroutines.cancel
import kotlinx.coroutines.currentCoroutineContext
import kotlinx.coroutines.flow.MutableStateFlow
import kotlinx.coroutines.runBlocking
import kotlinx.serialization.json.JsonObject
import kotlinx.serialization.json.buildJsonArray
import kotlinx.serialization.json.buildJsonObject
import kotlinx.serialization.json.put
import org.junit.Assert.assertEquals
import org.junit.Assert.assertFalse
import org.junit.Assert.assertNotNull
import org.junit.Assert.assertNull
import org.junit.Assert.assertTrue
import org.junit.Test
import org.w3c.dom.Element
import persona.core.contracts.HubScope
import persona.core.contracts.InboxFolderMove
import persona.core.contracts.Interaction
import persona.core.contracts.Item
import persona.core.contracts.ItemsEvent
import persona.core.contracts.ItemsResponse
import persona.core.contracts.Machine
import persona.core.contracts.Resolution
import persona.core.contracts.Session
import persona.core.contracts.SessionKey
import persona.core.contracts.api.ChatTransport
import persona.core.contracts.api.InboxActionsTransport
import persona.core.contracts.api.InboxAssistantTransport
import persona.core.contracts.api.InboxBulkAction
import persona.core.contracts.api.InboxCreateTaskRequest
import persona.core.contracts.api.InboxCreatedTask
import persona.core.contracts.api.InboxDoneTarget
import persona.core.contracts.api.InboxItemContext
import persona.core.contracts.api.InboxPersonalTodoCreated
import persona.core.contracts.api.InboxPersonalTodoRequest
import persona.core.contracts.api.ItemsQuery
import persona.core.contracts.api.RequestManager
import persona.core.demo.DemoHub
import persona.spacepro.state.HubParitySnapshot
import persona.spacepro.state.InboxItemSummary
import persona.spacepro.state.OptimisticStatus
import persona.spacepro.state.ScrollTailFingerprint
import persona.spacepro.state.SessionItemsLoadState
import persona.spacepro.state.SpaceProDemoTransport
import persona.spacepro.state.SpatialFollowBottomPolicy
import persona.spacepro.state.SpatialHubRuntime
import persona.spacepro.state.SpatialInboxCoordinator
import persona.spacepro.state.SpatialInboxModel
import persona.spacepro.state.SpatialInboxUndoToken
import persona.spacepro.state.SpatialInboxWorkbenchState
import persona.spacepro.state.SpatialOlderPageMergeResult
import persona.spacepro.state.SpatialParityCodecs
import persona.spacepro.state.SpatialSessionStreamCoordinator
import persona.spacepro.state.SpatialTranscriptPagingModel
import persona.spacepro.state.SpatialUiState
import persona.spacepro.state.SpatialUnreadTailTracker
import persona.spacepro.state.TranscriptRow

class SpaceProWave37TranscriptPagingTest {

    private fun awaitCondition(timeoutMs: Long = 3_000L, predicate: () -> Boolean) {
        val deadline = System.currentTimeMillis() + timeoutMs
        while (System.currentTimeMillis() < deadline) {
            if (predicate()) return
            Thread.sleep(10L)
        }
        assertTrue("Condition not met within ${timeoutMs}ms", predicate())
    }

    private open class FakeChatTransport(
        var onItems: suspend (SessionKey, ItemsQuery) -> ItemsResponse = { _, _ -> ItemsResponse() },
        var onFullItem: suspend (SessionKey, String) -> Item = { _, id -> Item(id = id, seq = 1, kind = "text", text = "full") },
    ) : ChatTransport {
        override suspend fun machines(): List<Machine> = emptyList()
        override suspend fun sessions(): List<Session> = emptyList()
        override suspend fun items(session: SessionKey, query: ItemsQuery): ItemsResponse = onItems(session, query)
        override suspend fun interactions(): List<Interaction> = emptyList()
        override suspend fun resolve(id: String, resolution: Resolution) = Unit
        override suspend fun image(session: SessionKey, itemId: String): ByteArray = ByteArray(0)
        override suspend fun fullItem(session: SessionKey, itemId: String): Item = onFullItem(session, itemId)
    }

    private class FakeInboxTransport(
        var onInboxManagers: suspend () -> List<String>? = { listOf("assistant") },
        var onBulk: suspend (List<InboxDoneTarget>, InboxBulkAction) -> JsonObject = { items, _ ->
            buildJsonObject {
                put("changed", buildJsonArray { items.forEach { add(buildJsonObject { put("id", it.id) }) } })
            }
        },
        var onMutes: suspend () -> JsonObject = { buildJsonObject { put("mutes", buildJsonArray {}) } },
    ) : InboxAssistantTransport {
        override val scope: String = "test"
        override suspend fun inbox(): JsonObject = JsonObject(emptyMap())
        override suspend fun setDone(itemId: String, done: Boolean): JsonObject = JsonObject(emptyMap())
        override suspend fun reply(itemId: String?, feedId: String?, text: String, clientId: String): JsonObject = JsonObject(emptyMap())
        override suspend fun messages(feedId: String, around: Long?, before: String?, after: String?): JsonObject = JsonObject(emptyMap())
        override suspend fun assistant(): JsonObject = JsonObject(emptyMap())
        override suspend fun createConversation(main: Boolean): JsonObject = JsonObject(emptyMap())
        override suspend fun pins(): JsonObject = JsonObject(emptyMap())
        override suspend fun mutes(): JsonObject = JsonObject(emptyMap())
        override suspend fun media(ref: String): ByteArray = ByteArray(0)
        override suspend fun inboxManagers(): List<String>? = onInboxManagers()
        override suspend fun inboxFolders(sources: String?): JsonObject = JsonObject(emptyMap())
        override suspend fun moveInboxItemFolder(itemId: String, move: InboxFolderMove): JsonObject = JsonObject(emptyMap())
        override suspend fun suggestion(itemId: String, version: Long, action: String, text: String?, clientId: String): JsonObject = JsonObject(emptyMap())
        override suspend fun bulk(items: List<InboxDoneTarget>, action: InboxBulkAction): JsonObject = onBulk(items, action)
        override suspend fun inboxMutes(): JsonObject = onMutes()
        override suspend fun muteInbox(itemId: String, tag: String): JsonObject = JsonObject(emptyMap())
        override suspend fun unmuteInbox(id: String) = Unit
        override suspend fun handOff(itemId: String, text: String, clientId: String): JsonObject = JsonObject(emptyMap())
    }

    private class FakeInboxActions(
        var onCollectNow: suspend () -> Unit = {},
        var onListSections: suspend (String?) -> List<String> = { listOf("Today") },
        var onCreatePersonalTodo: suspend (InboxPersonalTodoRequest, String?) -> InboxPersonalTodoCreated? = { req, _ ->
            InboxPersonalTodoCreated(todoId = "pt1", title = req.title ?: "todo")
        },
    ) : InboxActionsTransport {
        override suspend fun collectNow() = onCollectNow()
        override suspend fun context(itemId: String): InboxItemContext = InboxItemContext("")
        override suspend fun draft(itemId: String, instruction: String): String = "draft"
        override suspend fun createTaskFromInbox(request: InboxCreateTaskRequest, manager: String?): InboxCreatedTask =
            InboxCreatedTask(id = "t1", title = request.title)
        override suspend fun listPersonalTodoSections(manager: String?): List<String> = onListSections(manager)
        override suspend fun createPersonalTodoFromInbox(
            request: InboxPersonalTodoRequest,
            manager: String?,
        ): InboxPersonalTodoCreated? = onCreatePersonalTodo(request, manager)
    }

    private fun buildStreamHarness(
        chat: ChatTransport,
        hubGen: Long = 10L,
    ): Triple<SpatialHubRuntime, MutableStateFlow<SpatialUiState>, SpatialSessionStreamCoordinator> {
        val scope = CoroutineScope(SupervisorJob() + Dispatchers.IO)
        val state = MutableStateFlow(SpatialUiState())
        val runtime = SpatialHubRuntime().apply {
            synchronized(hubStorageLock) {
                lifecycleGen = hubGen
                hubCoroutineScope = scope
                activeChatTransport = chat
                activeHubScope = HubScope("hub-1", "gen-$hubGen")
            }
        }
        val coordinator = SpatialSessionStreamCoordinator(
            runtime = runtime,
            state = state,
            defaultScope = scope,
            onSubscribeTerminalAtCurrentSize = { _, _, _ -> false },
            onApplyTerminalEvent = { _, _ -> },
            onEnsureTerminalPreview = { _, _, _ -> },
            onRefreshSessionFiles = {},
            onRefreshSessionReview = {},
            onRefreshLiveSnapshot = { _, _, _, _, _, _, _, _ -> },
            onRefreshHubParity = { _, _, _ -> },
        )
        return Triple(runtime, state, coordinator)
    }

    // =========================================================================
    // 1. Pure SpatialTranscriptPagingModel, Header Offset & mergeSessionItems
    // =========================================================================

    @Test
    fun pureModelHeaderOffsetArithmeticCoversBoundaries() {
        assertEquals(0, SpatialTranscriptPagingModel.listIndexForTimelineRow(0, hasOlderHeader = false))
        assertEquals(1, SpatialTranscriptPagingModel.listIndexForTimelineRow(0, hasOlderHeader = true))
        assertEquals(4, SpatialTranscriptPagingModel.listIndexForTimelineRow(4, hasOlderHeader = false))
        assertEquals(5, SpatialTranscriptPagingModel.listIndexForTimelineRow(4, hasOlderHeader = true))
        assertEquals(1, SpatialTranscriptPagingModel.listIndexForTimelineRow(-3, hasOlderHeader = true))

        assertEquals(0, SpatialTranscriptPagingModel.lastListIndex(timelineSize = 0, hasOlderHeader = false))
        assertEquals(0, SpatialTranscriptPagingModel.lastListIndex(timelineSize = 0, hasOlderHeader = true))
        assertEquals(0, SpatialTranscriptPagingModel.lastListIndex(timelineSize = 1, hasOlderHeader = false))
        assertEquals(1, SpatialTranscriptPagingModel.lastListIndex(timelineSize = 1, hasOlderHeader = true))
        assertEquals(9, SpatialTranscriptPagingModel.lastListIndex(timelineSize = 10, hasOlderHeader = false))
        assertEquals(10, SpatialTranscriptPagingModel.lastListIndex(timelineSize = 10, hasOlderHeader = true))
    }

    @Test
    fun pureModelTailMergeClearsOlderErrorPreservesProgressAndHandlesBacklogSeeding() {
        // Starred jump inserted seq=5 while contiguous tail starts at seq=50.
        val starredJumpItem = Item(id = "star-5", seq = 5, role = "assistant", kind = "text", text = "Older star")
        val tailResp = ItemsResponse(
            items = listOf(
                Item(id = "i-50", seq = 50, role = "user", kind = "text", text = "Hi"),
                Item(id = "i-51", seq = 51, role = "assistant", kind = "text", text = "Hello"),
            ),
            hasMore = true,
            fromSeq = 50,
            toSeq = 51,
            history = "epoch-A",
        )
        val initial = SpatialTranscriptPagingModel.mergeTailLoadState(
            prev = null,
            existingItems = listOf(starredJumpItem),
            response = tailResp,
            fallbackRetryArmed = false,
        )
        assertFalse(initial.historyEpochChanged)
        assertTrue(initial.loadState.anchored)
        assertTrue(initial.loadState.hasOlder)
        assertEquals("Contiguous oldestSeq must stay at 50 rather than skipping gap to star-5", 50, initial.loadState.oldestSeq)
        assertEquals("epoch-A", initial.loadState.historyToken)

        // P1-1: Non-epoch authoritative tail merge MUST clear stale olderError even when hasMore flips false!
        val withStaleError = initial.loadState.copy(olderError = "Previous older load timed out")
        val afterNonEpochTail = SpatialTranscriptPagingModel.mergeTailLoadState(
            prev = withStaleError,
            existingItems = initial.items,
            response = tailResp.copy(hasMore = false),
            fallbackRetryArmed = false,
        )
        assertFalse(afterNonEpochTail.historyEpochChanged)
        assertFalse(afterNonEpochTail.loadState.hasOlder)
        assertNull("Non-epoch tail merge must clear stale olderError", afterNonEpochTail.loadState.olderError)

        // User paged all the way to seq=1 (hasOlder becomes false), then reconnect tail reload returns fromSeq=50, hasMore=true.
        val pagedToStart = initial.loadState.copy(hasOlder = false, oldestSeq = 1)
        val afterReconnect = SpatialTranscriptPagingModel.mergeTailLoadState(
            prev = pagedToStart,
            existingItems = initial.items,
            response = tailResp,
            fallbackRetryArmed = false,
        )
        assertFalse(afterReconnect.historyEpochChanged)
        assertEquals(1, afterReconnect.loadState.oldestSeq)
        assertFalse("Reconnect tail must NOT resurrect hasOlder after user paged to beginning", afterReconnect.loadState.hasOlder)

        // History epoch changes (compaction/rewind) -> resets items, oldestSeq, and flags historyEpochChanged.
        val rewoundResp = ItemsResponse(
            items = listOf(Item(id = "r-10", seq = 10, role = "assistant", kind = "text", text = "Compacted")),
            hasMore = false,
            fromSeq = 10,
            toSeq = 10,
            history = "epoch-B",
        )
        val afterRewind = SpatialTranscriptPagingModel.mergeTailLoadState(
            prev = afterReconnect.loadState.copy(olderError = "stale"),
            existingItems = afterReconnect.items,
            response = rewoundResp,
            fallbackRetryArmed = false,
        )
        assertTrue(afterRewind.historyEpochChanged)
        assertEquals(listOf("r-10"), afterRewind.items.map { it.id })
        assertEquals(10, afterRewind.loadState.oldestSeq)
        assertFalse(afterRewind.loadState.hasOlder)
        assertNull(afterRewind.loadState.olderError)
        assertEquals("epoch-B", afterRewind.loadState.historyToken)

        // P2-7: Backlog-only anchoring (prev == null) seeds hasOlder, oldestSeq, and historyToken from ItemsEvent!
        val backlogEvent = ItemsEvent(
            machineId = "m1",
            sessionId = "s1",
            items = listOf(Item(id = "b-40", seq = 40, role = "assistant", kind = "text", text = "Backlog")),
            history = "epoch-C",
            fromSeq = 40,
            backlog = true,
            hasMore = null,
            fallback = false,
        )
        val seededFromBacklog = SpatialTranscriptPagingModel.applyLiveBacklogLoadState(
            prev = null,
            existingItems = emptyList(),
            event = backlogEvent,
        )
        assertTrue(seededFromBacklog.loadState.anchored)
        assertTrue("Backlog starting at seq=40 with null prev must seed hasOlder=true", seededFromBacklog.loadState.hasOlder)
        assertEquals(40, seededFromBacklog.loadState.oldestSeq)
        assertEquals("epoch-C", seededFromBacklog.loadState.historyToken)

        // Backlog with explicit hasMore=false and stale olderError clears olderError and sets hasOlder=false.
        val clearedByBacklog = SpatialTranscriptPagingModel.applyLiveBacklogLoadState(
            prev = seededFromBacklog.loadState.copy(olderError = "transient"),
            existingItems = seededFromBacklog.items,
            event = backlogEvent.copy(hasMore = false),
        )
        assertFalse(clearedByBacklog.loadState.hasOlder)
        assertNull(clearedByBacklog.loadState.olderError)
    }

    @Test
    fun pureModelOlderPageGuardsZeroProgressLoopAndEpochMismatch() {
        val prev = SessionItemsLoadState(anchored = true, hasOlder = true, oldestSeq = 20, historyToken = "h1", loadingOlder = true)
        val existing = listOf(Item(id = "i-20", seq = 20, role = "user", kind = "text", text = "now"))

        val stalled = SpatialTranscriptPagingModel.mergeOlderPageState(
            prev = prev,
            existingItems = existing,
            response = ItemsResponse(items = emptyList(), hasMore = true, fromSeq = 20, history = "h1"),
            expectedHistory = "h1",
        )
        assertTrue(stalled is SpatialOlderPageMergeResult.Applied)
        val applied = stalled as SpatialOlderPageMergeResult.Applied
        assertFalse("Zero-progress older page must clear hasOlder to prevent infinite loops", applied.loadState.hasOlder)
        assertFalse(applied.loadState.loadingOlder)

        val mismatch = SpatialTranscriptPagingModel.mergeOlderPageState(
            prev = prev,
            existingItems = existing,
            response = ItemsResponse(items = listOf(Item(id = "x", seq = 15, text = "x")), hasMore = false, history = "h2"),
            expectedHistory = "h1",
        )
        assertEquals(SpatialOlderPageMergeResult.EpochChanged, mismatch)
    }

    @Test
    fun mergeSessionItemsNeverReTruncatesAndResolveExpandedRejectsStillTruncatedFallback() {
        val expanded = Item(
            id = "big-1",
            seq = 42,
            role = "assistant",
            kind = "text",
            text = "A".repeat(4000),
            fullSize = null,
            clientMsgId = "cid-1",
        )
        val truncatedSummary = Item(
            id = "big-1",
            seq = 42,
            role = "assistant",
            kind = "text",
            text = "A".repeat(200) + "…",
            fullSize = 4000,
        )
        val merged = SpatialParityCodecs.mergeSessionItems(listOf(expanded), listOf(truncatedSummary))
        assertEquals(1, merged.size)
        assertNull("Expanded fullSize=null must not be overwritten by truncated summary", merged[0].fullSize)
        assertEquals(4000, merged[0].text.orEmpty().length)
        assertEquals("cid-1", merged[0].clientMsgId)

        val expandedFromTruncated = SpatialParityCodecs.mergeSessionItems(listOf(truncatedSummary), listOf(expanded))
        assertNull(expandedFromTruncated[0].fullSize)
        assertEquals(4000, expandedFromTruncated[0].text.orEmpty().length)

        // P1-4: resolveExpandedItem rejects identical/shorter still-truncated fallback, accepts longer or null fullSize!
        assertNull(
            "Unchanged still-truncated fallback must return null so fullSize stays intact",
            SpatialTranscriptPagingModel.resolveExpandedItem(truncatedSummary, truncatedSummary),
        )
        val longerStillMarked = truncatedSummary.copy(text = "A".repeat(4000), fullSize = 4000)
        val resolvedLonger = SpatialTranscriptPagingModel.resolveExpandedItem(truncatedSummary, longerStillMarked)
        assertNotNull(resolvedLonger)
        assertNull(resolvedLonger!!.fullSize)
        assertEquals(4000, resolvedLonger.text.orEmpty().length)
    }

    @Test
    fun pureFormattingTruncationCheckAndCredentialRedaction() {
        assertEquals("512 B", SpatialTranscriptPagingModel.formatByteSize(512))
        assertEquals("2.5 KB", SpatialTranscriptPagingModel.formatByteSize(2560))
        assertEquals("21 KB", SpatialTranscriptPagingModel.formatByteSize(21_702))
        assertEquals("1.5 MB", SpatialTranscriptPagingModel.formatByteSize(1_572_864))

        val truncatedRow = TranscriptRow.MessageRow(
            stableId = "m1",
            isUser = false,
            text = "preview…",
            itemId = "m1",
            fullSize = 21_702,
        )
        assertTrue(SpatialTranscriptPagingModel.isRowTruncated(truncatedRow))
        assertFalse(SpatialTranscriptPagingModel.isRowTruncated(truncatedRow.copy(fullSize = null)))
        assertFalse(SpatialTranscriptPagingModel.isRowTruncated(truncatedRow.copy(optimisticStatus = OptimisticStatus.Processing)))

        val err = IllegalStateException("Failed GET https://alice:s3cr3t@hub.example.test/api with Bearer topsecret-tok-99")
        val redacted = SpatialTranscriptPagingModel.redactError(err, "en")
        assertFalse("Must redact Bearer tokens", redacted.contains("topsecret-tok-99"))
        assertFalse("Must redact URL userinfo credentials", redacted.contains("s3cr3t"))
    }

    // =========================================================================
    // 2. Scroll Prepend Protection & Unread Tail Tracker (P1-3)
    // =========================================================================

    @Test
    fun followBottomSkipsPureHeadPrependAndUnreadTrackerSkipsUserEchoAndOptimisticAnchor() {
        val key = SessionKey("m1", "s1")
        val beforePrepend = ScrollTailFingerprint(
            sessionKey = key,
            itemCount = 8,
            tailLength = 40,
            tailId = "msg-43",
            tailRevision = 2,
            headId = "msg-36",
        )
        val afterPrepend = beforePrepend.copy(
            itemCount = 10,
            headId = "demo-older-user-1",
        )
        assertFalse(
            "Pure older-history prepend must NEVER yank viewport down to bottom even when wasPinnedToBottom=true",
            SpatialFollowBottomPolicy.shouldAutoScroll(wasPinnedToBottom = true, previous = beforePrepend, current = afterPrepend),
        )
        val afterNewTail = afterPrepend.copy(itemCount = 11, tailId = "msg-44", tailLength = 18)
        assertTrue(
            "New tail arrival while pinned must auto-scroll",
            SpatialFollowBottomPolicy.shouldAutoScroll(wasPinnedToBottom = true, previous = afterPrepend, current = afterNewTail),
        )

        val tracker = SpatialUnreadTailTracker()
        val r36 = TranscriptRow.MessageRow(stableId = "36", isUser = true, text = "Q1")
        val r37 = TranscriptRow.MessageRow(stableId = "37", isUser = false, text = "A1", fullSize = 2000, itemId = "37")
        val optTail = TranscriptRow.MessageRow(stableId = "opt-1", isUser = true, text = "Sending…", optimisticStatus = OptimisticStatus.Processing)
        // P1-3(b): Resetting while tail is an optimistic row anchors on last COMMITTED row (r37), not ephemeral opt-1!
        assertEquals(0, tracker.onUpdate(key, listOf(r36, r37, optTail), isPinnedToBottom = true))

        // User scrolls up.
        assertEquals(0, tracker.onUpdate(key, listOf(r36, r37, optTail), isPinnedToBottom = false))

        // P1-3(a): Optimistic user row is replaced by committed user echo -> MUST NOT be counted as unread!
        val userEcho = TranscriptRow.MessageRow(stableId = "38-user", isUser = true, text = "Sending…")
        assertEquals(0, tracker.onUpdate(key, listOf(r36, r37, userEcho), isPinnedToBottom = false))

        // Prepending 2 older messages at the top while scrolled up keeps unreadCount == 0.
        val r34 = TranscriptRow.MessageRow(stableId = "34", isUser = true, text = "Earlier Q")
        val r35 = TranscriptRow.MessageRow(stableId = "35", isUser = false, text = "Earlier A")
        val withOlder = listOf(r34, r35, r36, r37, userEcho)
        assertEquals(0, tracker.onUpdate(key, withOlder, isPinnedToBottom = false))

        // Expanding truncated middle row r37 keeps unreadCount == 0.
        val withExpanded = listOf(r34, r35, r36, r37.copy(text = "A1 full text", fullSize = null), userEcho)
        assertEquals(0, tracker.onUpdate(key, withExpanded, isPinnedToBottom = false))

        // New assistant reply arrives at tail -> unreadCount == 1; streaming token growth keeps unreadCount == 1.
        val r39 = TranscriptRow.MessageRow(stableId = "39", isUser = false, text = "Streaming…")
        assertEquals(1, tracker.onUpdate(key, withExpanded + r39, isPinnedToBottom = false))
        assertEquals(1, tracker.onUpdate(key, withExpanded + r39.copy(text = "Streaming… more tokens"), isPinnedToBottom = false))

        // Second assistant reply bumps unreadCount to 2.
        val r40 = TranscriptRow.MessageRow(stableId = "40", isUser = false, text = "Follow-up")
        assertEquals(2, tracker.onUpdate(key, withExpanded + r39 + r40, isPinnedToBottom = false))

        // Scrolling back to bottom resets unreadCount to 0.
        assertEquals(0, tracker.onUpdate(key, withExpanded + r39 + r40, isPinnedToBottom = true))
    }

    // =========================================================================
    // 3. Live SpatialSessionStreamCoordinator Paging, fullItem, Re-entrancy & Fencing
    // =========================================================================

    @Test
    fun streamCoordinatorLoadsOlderPagesHandlesReentrancyStillTruncatedFallbackAndLiveBacklog() {
        val key = SessionKey("m1", "s1")
        val olderCalls = AtomicInteger(0)
        val olderGate = CompletableDeferred<Unit>()
        val olderInFlight = CountDownLatch(1)
        val failNextOlder = AtomicInteger(1)
        val fullCallNum = AtomicInteger(0)
        val fakeChat = FakeChatTransport(
            onItems = { _, query ->
                if (query.beforeSeq == null) {
                    ItemsResponse(
                        items = listOf(
                            Item(id = "i-20", seq = 20, role = "user", kind = "text", text = "Latest question"),
                            Item(id = "i-21", seq = 21, role = "assistant", kind = "text", text = "Cut preview…", fullSize = 8192),
                        ),
                        hasMore = true,
                        fromSeq = 20,
                        toSeq = 21,
                        history = "h1",
                    )
                } else {
                    val callIdx = olderCalls.incrementAndGet()
                    if (failNextOlder.getAndDecrement() > 0) {
                        throw IllegalStateException("Timeout Bearer secret-older-token")
                    }
                    if (callIdx == 2) {
                        olderInFlight.countDown()
                        olderGate.await()
                    }
                    assertEquals(20, query.beforeSeq)
                    ItemsResponse(
                        items = listOf(
                            Item(id = "i-18", seq = 18, role = "user", kind = "text", text = "Earlier Q"),
                            Item(id = "i-19", seq = 19, role = "assistant", kind = "text", text = "Earlier A"),
                        ),
                        hasMore = false,
                        fromSeq = 18,
                        toSeq = 19,
                        history = "h1",
                    )
                }
            },
            onFullItem = { _, itemId ->
                when (fullCallNum.incrementAndGet()) {
                    1 -> throw IllegalStateException("502 https://u:pass99@hub.example.test/full")
                    // P1-4: Server returns still-truncated unchanged preview -> must keep fullSize and record error!
                    2 -> Item(id = itemId, seq = 21, role = "assistant", kind = "text", text = "Cut preview…", fullSize = 8192)
                    else -> Item(
                        id = itemId,
                        seq = 21,
                        role = "assistant",
                        kind = "text",
                        text = "Complete uncut report body for $itemId",
                        fullSize = 8192, // Longer text clears fullSize cleanly.
                    )
                }
            },
        )
        val (runtime, state, coordinator) = buildStreamHarness(fakeChat)
        try {
            coordinator.loadSessionItems(key, expectedHubGen = 10L)
            awaitCondition { state.value.itemsLoadBySession[key]?.anchored == true }
            assertTrue(state.value.itemsLoadBySession[key]?.hasOlder == true)
            assertEquals(20, state.value.itemsLoadBySession[key]?.oldestSeq)

            // 1. First loadOlder fails with redacted error, then concurrent re-entrancy guard allows only 1 wire request.
            coordinator.loadOlderSessionItems(key, expectedHubGen = 10L)
            awaitCondition { state.value.itemsLoadBySession[key]?.olderError != null }
            val olderErr = state.value.itemsLoadBySession[key]?.olderError.orEmpty()
            assertFalse("olderError must redact Bearer tokens", olderErr.contains("secret-older-token"))
            assertFalse(state.value.itemsLoadBySession[key]?.loadingOlder == true)

            coordinator.loadOlderSessionItems(key, expectedHubGen = 10L)
            assertTrue(olderInFlight.await(2, TimeUnit.SECONDS))
            // Second overlapping call while loadingOlder=true MUST be ignored!
            coordinator.loadOlderSessionItems(key, expectedHubGen = 10L)
            assertEquals("Re-entrant loadOlderSessionItems while in-flight must not issue duplicate wire call", 2, olderCalls.get())
            olderGate.complete(Unit)

            awaitCondition { state.value.itemsBySession[key].orEmpty().size == 4 }
            assertEquals(listOf(18, 19, 20, 21), state.value.itemsBySession[key].orEmpty().map { it.seq })
            assertFalse(state.value.itemsLoadBySession[key]?.hasOlder == true)
            assertEquals(18, state.value.itemsLoadBySession[key]?.oldestSeq)
            assertNull(state.value.itemsLoadBySession[key]?.olderError)

            // 2. First expandFullItem fails with redacted error; second returns still-truncated fallback (keeps fullSize!).
            coordinator.expandFullItem(key, "i-21", expectedHubGen = 10L)
            awaitCondition { state.value.itemsLoadBySession[key]?.itemExpandErrorsById?.containsKey("i-21") == true }
            val expandErr = state.value.itemsLoadBySession[key]?.itemExpandErrorsById?.get("i-21").orEmpty()
            assertFalse("expandError must redact URL credentials", expandErr.contains("pass99"))

            coordinator.expandFullItem(key, "i-21", expectedHubGen = 10L)
            awaitCondition { fullCallNum.get() == 2 && "i-21" !in state.value.itemsLoadBySession[key]?.expandingItemIds.orEmpty() }
            assertEquals(
                "Still-truncated fallback MUST preserve fullSize so Retry affordance stays available",
                8192,
                state.value.itemsBySession[key].orEmpty().first { it.id == "i-21" }.fullSize,
            )
            assertTrue(state.value.itemsLoadBySession[key]?.itemExpandErrorsById?.containsKey("i-21") == true)

            // Third expandFullItem succeeds -> replaces truncated item & clears fullSize.
            coordinator.expandFullItem(key, "i-21", expectedHubGen = 10L)
            awaitCondition {
                state.value.itemsBySession[key].orEmpty().firstOrNull { it.id == "i-21" }?.fullSize == null
            }
            val expandedItem = state.value.itemsBySession[key].orEmpty().first { it.id == "i-21" }
            assertEquals("Complete uncut report body for i-21", expandedItem.text)
            assertTrue(state.value.itemsLoadBySession[key]?.expandingItemIds.orEmpty().isEmpty())
            assertTrue(state.value.itemsLoadBySession[key]?.itemExpandErrorsById.orEmpty().isEmpty())

            // 3. Live ItemsEvent(backlog = true) carrying truncated i-21 preserves expanded text AND oldestSeq/hasOlder!
            coordinator.applyServerEventForTest(
                ItemsEvent(
                    machineId = "m1",
                    sessionId = "s1",
                    items = listOf(Item(id = "i-21", seq = 21, role = "assistant", kind = "text", text = "Cut preview…", fullSize = 8192)),
                    history = "h1",
                    fromSeq = 20,
                    hasMore = true,
                    backlog = true,
                    fallback = false,
                ),
                expectedHubGen = 10L,
            )
            val postBacklogItem = state.value.itemsBySession[key].orEmpty().first { it.id == "i-21" }
            assertNull(postBacklogItem.fullSize)
            assertEquals("Complete uncut report body for i-21", postBacklogItem.text)
            assertEquals(18, state.value.itemsLoadBySession[key]?.oldestSeq)
            assertFalse(state.value.itemsLoadBySession[key]?.hasOlder == true)
        } finally {
            synchronized(runtime.hubStorageLock) {
                runtime.hubCoroutineScope?.cancel()
            }
        }
    }

    @Test
    fun streamCoordinatorFencesMidFlightHubGenForFullItemAndReloadsOnOlderEpochMismatch() {
        val key = SessionKey("m1", "s1")
        val olderGate = CompletableDeferred<Unit>()
        val olderStarted = CountDownLatch(1)
        val fullGate = CompletableDeferred<Unit>()
        val fullStarted = CountDownLatch(1)
        val tailCalls = AtomicInteger(0)
        val fakeChat = FakeChatTransport(
            onItems = { _, query ->
                if (query.beforeSeq == null) {
                    val call = tailCalls.incrementAndGet()
                    if (call == 1) {
                        ItemsResponse(
                            items = listOf(Item(id = "i-10", seq = 10, role = "user", kind = "text", text = "old epoch")),
                            hasMore = true,
                            fromSeq = 10,
                            history = "epoch-1",
                        )
                    } else {
                        ItemsResponse(
                            items = listOf(Item(id = "i-1", seq = 1, role = "assistant", kind = "text", text = "new epoch…", fullSize = 4096)),
                            hasMore = false,
                            fromSeq = 1,
                            history = "epoch-2",
                        )
                    }
                } else {
                    olderStarted.countDown()
                    olderGate.await()
                    ItemsResponse(
                        items = listOf(Item(id = "stale-5", seq = 5, role = "user", kind = "text", text = "mismatched")),
                        hasMore = false,
                        fromSeq = 5,
                        history = "epoch-2",
                    )
                }
            },
            onFullItem = { _, itemId ->
                fullStarted.countDown()
                fullGate.await()
                Item(id = itemId, seq = 1, role = "assistant", kind = "text", text = "stale-hub-gen-payload", fullSize = null)
            },
        )
        val (runtime, state, coordinator) = buildStreamHarness(fakeChat)
        try {
            coordinator.loadSessionItems(key, expectedHubGen = 10L)
            awaitCondition { state.value.itemsLoadBySession[key]?.anchored == true }

            // 1. Older page hits epoch mismatch -> discards stale-5 and re-anchors tail on epoch-2!
            coordinator.loadOlderSessionItems(key, expectedHubGen = 10L)
            assertTrue(olderStarted.await(2, TimeUnit.SECONDS))
            olderGate.complete(Unit)
            awaitCondition { state.value.itemsLoadBySession[key]?.historyToken == "epoch-2" }
            assertEquals(listOf("i-1"), state.value.itemsBySession[key].orEmpty().map { it.id })
            assertFalse(state.value.itemsLoadBySession[key]?.loadingOlder == true)

            // 2. Launch expandFullItem, bump lifecycleGen MID-FLIGHT -> stale fullItem response MUST be discarded!
            coordinator.expandFullItem(key, "i-1", expectedHubGen = 10L)
            assertTrue(fullStarted.await(2, TimeUnit.SECONDS))
            synchronized(runtime.hubStorageLock) {
                runtime.lifecycleGen = 11L
            }
            fullGate.complete(Unit)
            Thread.sleep(60L)
            val currentItem = state.value.itemsBySession[key].orEmpty().first { it.id == "i-1" }
            assertEquals("Mid-flight hubGen bump must discard stale fullItem text", "new epoch…", currentItem.text)
            assertEquals(4096, currentItem.fullSize)
        } finally {
            synchronized(runtime.hubStorageLock) {
                runtime.hubCoroutineScope?.cancel()
            }
        }
    }

    // =========================================================================
    // 4. SpaceProDemoTransport Older & FullItem Overlay Verification (P2-8)
    // =========================================================================

    @Test
    fun demoTransportServesOlderOverlayAndFullItemWithoutMutatingInitialTail() {
        val demoJson = listOf(
            File("../core/demo/src/main/assets/demo/Demo.en.json"),
            File("android/core/demo/src/main/assets/demo/Demo.en.json"),
        ).first { it.isFile }.readText()
        val scope = CoroutineScope(SupervisorJob() + Dispatchers.IO)
        val demoHub = DemoHub(demoJson, scope)
        try {
            val lock = Any()
            val transport = SpaceProDemoTransport(
                delegate = demoHub,
                hubStorageLock = lock,
                syntheticItems = HashMap(),
                state = MutableStateFlow(SpatialUiState()),
                replyText = "Demo reply",
            )
            runBlocking {
                val assistant = demoHub.sessions().first { it.assistant }
                val baselineTail = demoHub.items(assistant.key, ItemsQuery())
                val minSeq = baselineTail.items.minOf { it.seq }
                assertTrue("Demo assistant seqs should leave room for older overlay", minSeq >= 3)

                val olderUser = Item(id = "ov-u1", seq = minSeq - 2, role = "user", kind = "text", text = "Older prompt")
                val olderTrunc = Item(id = "ov-a1", seq = minSeq - 1, role = "assistant", kind = "text", text = "Short…", fullSize = 2048)
                val olderFull = olderTrunc.copy(text = "Expanded complete demo summary", fullSize = null)
                transport.registerOlderOverlay(
                    sessionKey = assistant.key,
                    olderItems = listOf(olderUser, olderTrunc),
                    fullItemsById = mapOf("ov-a1" to olderFull),
                )

                // Tail query keeps exact baseline items while advertising hasMore=true and fromSeq=minSeq.
                val tail = transport.items(assistant.key, ItemsQuery())
                assertEquals(baselineTail.items.map { it.id }, tail.items.map { it.id })
                assertTrue(tail.hasMore)
                assertEquals(minSeq, tail.fromSeq)

                // beforeSeq query returns the overlay older page cleanly with hasMore=false.
                val olderPage = transport.items(assistant.key, ItemsQuery(beforeSeq = minSeq))
                assertEquals(listOf("ov-u1", "ov-a1"), olderPage.items.map { it.id })
                assertFalse(olderPage.hasMore)
                assertEquals(minSeq - 2, olderPage.fromSeq)

                // fullItem returns the registered uncut payload.
                val fetchedFull = transport.fullItem(assistant.key, "ov-a1")
                assertEquals("Expanded complete demo summary", fetchedFull.text)
                assertNull(fetchedFull.fullSize)
            }
        } finally {
            demoHub.close()
            scope.cancel()
        }
    }

    // =========================================================================
    // 5. Wave 36 PR #36261 P1/P2 Inbox Coordinator Follow-Ups
    // =========================================================================

    @Test
    fun parseBulkOutcomeRespectsExplicitEmptyChangedDeduplicatesSkippedFailedAndReadsAltIdKeys() {
        // P2-3: Explicit empty `changed: []` MUST NOT fall back to legacy `ids`.
        val explicitEmpty = buildJsonObject {
            put("changed", buildJsonArray {})
            put("ids", buildJsonArray { add(buildJsonObject { put("id", "i1") }) })
            put("unchanged", buildJsonArray { add(buildJsonObject { put("item_id", "i1") }) })
        }
        val emptyOutcome = SpatialInboxModel.parseBulkOutcome(explicitEmpty)
        assertTrue("Explicit empty changed must not fall back to ids", emptyOutcome.changedIds.isEmpty())
        assertEquals(listOf("i1"), emptyOutcome.unchangedIds)

        // P2-4: Deduplicate overlaps across changed/failed/skipped & extract id/item_id/hub_id.
        val overlapping = buildJsonObject {
            put("changed", buildJsonArray { add(buildJsonObject { put("id", "c1") }) })
            put("failed", buildJsonArray {
                add(buildJsonObject { put("item_id", "f1") })
                add(buildJsonObject { put("hub_id", "c1") }) // Already in changed -> excluded from failed!
                add(buildJsonObject { put("error", "no-id-error") }) // Id-less -> counted in skippedCount.
            })
            put("skipped", buildJsonArray {
                add(buildJsonObject { put("id", "f1") }) // Already in failed -> not double-counted!
                add(buildJsonObject { put("hub_id", "s1") })
            })
        }
        val outcome = SpatialInboxModel.parseBulkOutcome(overlapping)
        assertEquals(listOf("c1"), outcome.changedIds)
        assertEquals(listOf("f1"), outcome.failedIds)
        assertEquals("Only unique s1 + id-less failure should be in skippedCount", 2, outcome.skippedCount)
        assertEquals("totalNotChanged = 2 skipped + 1 failed = 3 (zero double-counting)", 3, outcome.totalNotChanged)
    }

    @Test
    fun wave36FollowUpUndoPreservesLocalAppIdNamespaceAndPartialHttpFailedIds() {
        val lock = Any()
        val gen = AtomicLong(1L)
        val scope = CoroutineScope(SupervisorJob() + Dispatchers.IO)
        val refreshCount = AtomicInteger(0)
        val undoCallNum = AtomicInteger(0)
        val undoTargetsSeen = CopyOnWriteArrayList<List<String>>()
        // P1-5: local InboxItemSummary.id differs from wire hubId!
        val item1 = InboxItemSummary(id = "local-app-1", hubId = "hub-1", manager = "work", source = "mail", title = "One", preview = "P1", done = false)
        val item2 = InboxItemSummary(id = "local-app-2", hubId = "hub-2", manager = "work", source = "mail", title = "Two", preview = "P2", done = false)
        val state = MutableStateFlow(
            SpatialUiState(
                hubParity = HubParitySnapshot(inboxItems = listOf(item1, item2)),
            ),
        )
        val fakeTransport = FakeInboxTransport(
            onBulk = { targets, action ->
                if (action == InboxBulkAction.Done) {
                    buildJsonObject {
                        put("changed", buildJsonArray { targets.forEach { add(buildJsonObject { put("id", it.id) }) } })
                    }
                } else {
                    undoTargetsSeen += targets.map { it.id }
                    if (undoCallNum.incrementAndGet() == 1) {
                        // HTTP 200 partial failure: hub-1 reopened, hub-2 returned in `failed` -> MUST keep local-app-2!
                        buildJsonObject {
                            put("changed", buildJsonArray { add(buildJsonObject { put("id", "hub-1") }) })
                            put("failed", buildJsonArray { add(buildJsonObject { put("item_id", "hub-2"); put("error", "busy") }) })
                        }
                    } else {
                        // Retry gets wholly `unchanged` -> MUST still refresh & clear pendingBulkUndo!
                        buildJsonObject {
                            put("changed", buildJsonArray {})
                            put("unchanged", buildJsonArray { add(buildJsonObject { put("id", "hub-2") }) })
                        }
                    }
                }
            },
        )
        val coord = SpatialInboxCoordinator(
            hubStorageLock = lock,
            state = state,
            defaultScope = scope,
            currentGenLocked = { gen.get() },
            activeScopeLocked = { scope },
            activeLiveConnectionLocked = { null },
            activeDemoHubLocked = { null },
            activeInboxTransportLocked = { fakeTransport },
            activeInboxActionsLocked = { FakeInboxActions() },
            onInboxChanged = { refreshCount.incrementAndGet() },
            transportProvider = { fakeTransport },
        )
        try {
            // 1. Bulk Done marks both done and stores appIdByTargetKey preserving local-app-1 / local-app-2.
            coord.bulkActOnItems(listOf("local-app-1", "local-app-2"), InboxBulkAction.Done, expectedHubGen = 1L)
            awaitCondition { !state.value.inboxWorkbench.bulkRunning && state.value.inboxWorkbench.pendingBulkUndo != null }
            assertEquals(setOf("local-app-1", "local-app-2"), state.value.inboxWorkbench.pendingBulkUndo!!.appIds)
            assertTrue(state.value.hubParity.inboxItems.all { it.done })

            // 2. First Undo: hub-1 reopens local-app-1 cleanly; hub-2 stays in remainingUndo with local-app-2!
            coord.undoLastBulk(expectedHubGen = 1L)
            awaitCondition { !state.value.inboxWorkbench.bulkRunning && undoCallNum.get() == 1 }
            assertFalse("local-app-1 must be reopened locally despite id != hubId", state.value.hubParity.inboxItems.first { it.id == "local-app-1" }.done)
            assertTrue("local-app-2 must remain done while failed", state.value.hubParity.inboxItems.first { it.id == "local-app-2" }.done)
            val remaining = state.value.inboxWorkbench.pendingBulkUndo
            assertNotNull(remaining)
            assertEquals(listOf("hub-2"), remaining!!.targets.map { it.id })
            assertEquals("Remaining undo appIds must preserve local-app-2 namespace", setOf("local-app-2"), remaining.appIds)

            // 3. Retry Undo sends ONLY hub-2, gets wholly unchanged, clears pendingBulkUndo, and still refreshes!
            val refreshesBeforeRetry = refreshCount.get()
            coord.undoLastBulk(expectedHubGen = 1L)
            awaitCondition { !state.value.inboxWorkbench.bulkRunning && undoCallNum.get() == 2 }
            assertEquals(listOf(listOf("hub-1", "hub-2"), listOf("hub-2")), undoTargetsSeen.toList())
            assertNull(state.value.inboxWorkbench.pendingBulkUndo)
            assertTrue("Wholly unchanged reopen must trigger refresh", refreshCount.get() > refreshesBeforeRetry)
        } finally {
            scope.cancel()
        }
    }

    @Test
    fun wave36FollowUpSectionsCacheInvalidationErrorSurfacingAndMutesRosterDiscovery() {
        val lock = Any()
        val gen = AtomicLong(1L)
        val scope = CoroutineScope(SupervisorJob() + Dispatchers.IO)
        val defaultGate = CompletableDeferred<Unit>()
        val defaultStarted = CountDownLatch(1)
        val mutesQueriedManagers = CopyOnWriteArrayList<String>()
        val failWorkSectionsOnce = AtomicInteger(1)
        val workSectionsVersion = AtomicInteger(0)
        val failManagersDiscoveryOnce = AtomicInteger(0)

        val workItem = InboxItemSummary(id = "i-work", hubId = "i-work", manager = "work", source = "mail", title = "Work", preview = "W", done = false)
        val state = MutableStateFlow(
            SpatialUiState(
                hubParity = HubParitySnapshot(
                    inboxItems = listOf(
                        InboxItemSummary(id = "i-default", hubId = "i-default", source = "mail", title = "Default", preview = "D", done = false),
                        workItem,
                    ),
                ),
            ),
        )
        val fakeTransport = FakeInboxTransport(
            onInboxManagers = {
                if (failManagersDiscoveryOnce.getAndDecrement() > 0) {
                    throw IllegalStateException("503 roster unavailable Bearer secret-mgr")
                }
                listOf("assistant", "ops")
            },
            onMutes = {
                val mgr = currentCoroutineContext()[RequestManager]?.id.orEmpty()
                mutesQueriedManagers += mgr
                if (mgr == "ops") {
                    buildJsonObject {
                        put("mutes", buildJsonArray {
                            add(buildJsonObject {
                                put("id", "mute-ops-1")
                                put("source", "github")
                                put("tag", "repo")
                                put("value", "example/ops-repo")
                            })
                        })
                    }
                } else {
                    buildJsonObject { put("mutes", buildJsonArray {}) }
                }
            },
        )
        val fakeActions = FakeInboxActions(
            onListSections = { mgr ->
                if (mgr == null) {
                    defaultStarted.countDown()
                    defaultGate.await()
                    listOf("DefaultToday", "DefaultLater")
                } else {
                    if (failWorkSectionsOnce.getAndDecrement() > 0) {
                        throw IllegalStateException("500 sections failed Bearer secret-sec")
                    }
                    val v = workSectionsVersion.incrementAndGet()
                    if (v == 1) listOf("WorkSprint") else listOf("WorkSprint", "WorkNewSection")
                }
            },
        )
        val coord = SpatialInboxCoordinator(
            hubStorageLock = lock,
            state = state,
            defaultScope = scope,
            currentGenLocked = { gen.get() },
            activeScopeLocked = { scope },
            activeLiveConnectionLocked = { null },
            activeDemoHubLocked = { null },
            activeInboxTransportLocked = { fakeTransport },
            activeInboxActionsLocked = { fakeActions },
            transportProvider = { fakeTransport },
            actionsProvider = { fakeActions },
        )
        try {
            // 1. P2-2: Non-unsupported failure on manager "work" surfaces redacted per-manager error while default is in-flight!
            coord.loadPersonalTodoSections(manager = null, expectedHubGen = 1L)
            assertTrue(defaultStarted.await(2, TimeUnit.SECONDS))
            coord.loadPersonalTodoSections(manager = "work", expectedHubGen = 1L)
            awaitCondition { state.value.inboxWorkbench.personalTodoSectionsErrorFor("work") != null }
            val secErr = state.value.inboxWorkbench.personalTodoSectionsErrorFor("work").orEmpty()
            assertFalse("Section error must redact Bearer token", secErr.contains("secret-sec"))
            assertFalse("work" in state.value.inboxWorkbench.personalTodoSectionsLoadedManagers)

            // Retry loads WorkSprint and clears per-manager error.
            coord.loadPersonalTodoSections(manager = "work", expectedHubGen = 1L)
            awaitCondition { "work" in state.value.inboxWorkbench.personalTodoSectionsLoadedManagers }
            assertEquals(listOf("WorkSprint"), state.value.inboxWorkbench.personalTodoSectionsFor("work"))
            assertNull(state.value.inboxWorkbench.personalTodoSectionsErrorFor("work"))

            defaultGate.complete(Unit)
            awaitCondition { "" in state.value.inboxWorkbench.personalTodoSectionsLoadedManagers }
            assertEquals(listOf("DefaultToday", "DefaultLater"), state.value.inboxWorkbench.personalTodoSectionsFor(null))
            assertEquals(listOf("DefaultToday", "DefaultLater"), state.value.inboxWorkbench.personalTodoSectionsFor("assistant"))

            // 2. P2-1: createPersonalTodoFromItem invalidates "work" sections cache so newly created section reloads!
            coord.createPersonalTodoFromItem(itemId = "i-work", title = "Ship", section = "WorkNewSection", expectedHubGen = 1L)
            awaitCondition { "work" !in state.value.inboxWorkbench.personalTodoSectionsLoadedManagers }
            coord.loadPersonalTodoSections(manager = "work", expectedHubGen = 1L)
            awaitCondition { "work" in state.value.inboxWorkbench.personalTodoSectionsLoadedManagers }
            assertEquals(listOf("WorkSprint", "WorkNewSection"), state.value.inboxWorkbench.personalTodoSectionsFor("work"))

            // 3. loadMutes queries zero-open-row manager "ops" via inboxManagers()!
            coord.loadMutes(force = true, expectedHubGen = 1L)
            awaitCondition { !state.value.inboxWorkbench.mutesLoading && state.value.inboxWorkbench.mutes.isNotEmpty() }
            assertTrue("" in mutesQueriedManagers)
            assertTrue("ops" in mutesQueriedManagers)
            assertEquals(listOf("mute-ops-1"), state.value.inboxWorkbench.mutes.map { it.id })
            assertNull(state.value.inboxWorkbench.mutesError)

            // 4. P2-5: Non-unsupported inboxManagers() failure surfaces redacted mutesError rather than failing silently!
            failManagersDiscoveryOnce.set(1)
            coord.loadMutes(force = true, expectedHubGen = 1L)
            awaitCondition { !state.value.inboxWorkbench.mutesLoading && state.value.inboxWorkbench.mutesError != null }
            val rosterErr = state.value.inboxWorkbench.mutesError.orEmpty()
            assertFalse("Roster error must redact Bearer token", rosterErr.contains("secret-mgr"))
        } finally {
            scope.cancel()
        }
    }

    // =========================================================================
    // 6. Strict XML DOM 3-Locale String, Plurals & Placeholder Parity (P2-8)
    // =========================================================================

    @Test
    fun wave37StringsPluralsAndPlaceholdersMatchAcrossEnZhJaViaXmlDom() {
        val resDir = listOf(
            File("src/main/res"),
            File("spacepro/src/main/res"),
            File("android/spacepro/src/main/res"),
        ).firstOrNull { it.isDirectory }
            ?: error("Could not locate spacepro res directory from ${File(".").absolutePath}")

        val placeholderRegex = Regex("""%\d+\$[sd]""")
        val requiredStrings = mapOf(
            "spacepro_transcript_load_older" to emptyList(),
            "spacepro_transcript_loading_older" to emptyList(),
            "spacepro_transcript_show_full" to listOf("%1\$s"),
            "spacepro_transcript_expanding_full" to emptyList(),
            "spacepro_transcript_retry_full" to listOf("%1\$s"),
            "spacepro_transcript_jump_to_latest" to emptyList(),
            "spacepro_demo_older_user_prompt" to emptyList(),
            "spacepro_demo_older_report_preview" to emptyList(),
            "spacepro_demo_older_report_full" to emptyList(),
        )

        val dbf = DocumentBuilderFactory.newInstance()
        for (folder in listOf("values", "values-zh", "values-ja")) {
            val doc = dbf.newDocumentBuilder().parse(File(resDir, "$folder/strings.xml"))
            val stringsByName = HashMap<String, String>()
            val stringNodes = doc.getElementsByTagName("string")
            for (i in 0 until stringNodes.length) {
                val el = stringNodes.item(i) as Element
                stringsByName[el.getAttribute("name")] = el.textContent
            }
            for ((key, expectedPlaceholders) in requiredStrings) {
                val value = stringsByName[key]
                assertNotNull("Missing <string name=\"$key\"> in $folder/strings.xml", value)
                assertTrue("Empty string $key in $folder/strings.xml", value!!.isNotBlank())
                val actualPlaceholders = placeholderRegex.findAll(value).map { it.value }.toList()
                assertEquals("Placeholder mismatch for $key in $folder/strings.xml", expectedPlaceholders, actualPlaceholders)
            }

            val pluralsByName = HashMap<String, Map<String, String>>()
            val pluralNodes = doc.getElementsByTagName("plurals")
            for (i in 0 until pluralNodes.length) {
                val el = pluralNodes.item(i) as Element
                val items = HashMap<String, String>()
                val childItems = el.getElementsByTagName("item")
                for (j in 0 until childItems.length) {
                    val itemEl = childItems.item(j) as Element
                    items[itemEl.getAttribute("quantity")] = itemEl.textContent
                }
                pluralsByName[el.getAttribute("name")] = items
            }
            val newMsgPlural = pluralsByName["spacepro_transcript_new_messages"]
            assertNotNull("Missing <plurals name=\"spacepro_transcript_new_messages\"> in $folder/strings.xml", newMsgPlural)
            val expectedQuantities = if (folder == "values") setOf("one", "other") else setOf("other")
            assertEquals("Plural quantities mismatch in $folder/strings.xml", expectedQuantities, newMsgPlural!!.keys)
            for ((qty, text) in newMsgPlural) {
                val actualPlaceholders = placeholderRegex.findAll(text).map { it.value }.toList()
                assertEquals("Placeholder mismatch for spacepro_transcript_new_messages[$qty] in $folder", listOf("%1\$d"), actualPlaceholders)
            }
        }
    }
}
